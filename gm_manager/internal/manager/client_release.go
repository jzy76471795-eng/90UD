package manager

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"newadmin/internal/adminapi"
	"newadmin/internal/clientrelease"
)

const clientReleasePrefix = "gm_manager.client_release."
const clientChannelPrefix = "gm_manager.client_channel."
const clientReleaseAdmin = "/manage/v1/client-releases"
const clientReleasePlayer = "/launcher/v1/client-release"

func readClientRelease(ctx context.Context, db rowQuerier, section string) (clientrelease.Record, error) {
	var record clientrelease.Record
	var raw string
	err := db.QueryRowContext(ctx, "SELECT value FROM gmkit_config WHERE section=?", section).Scan(&raw)
	if err != nil {
		return record, err
	}
	err = json.Unmarshal([]byte(raw), &record)
	return record, err
}

func (s *Service) importClientRelease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Package clientrelease.Package `json:"package"`
		Title   string                `json:"title"`
		Notice  string                `json:"notice"`
	}
	if err := decode(w, r, &body); err != nil {
		writeError(w, err, "")
		return
	}
	body.Title, body.Notice = strings.TrimSpace(body.Title), strings.TrimSpace(body.Notice)
	pkg := body.Package
	if pkg.URL == "" || !validSharedPVFURL(pkg.URL) || !validSharedPVFURL(pkg.RepairURL) ||
		pkg.Size <= 0 || pkg.Size > clientrelease.MaxZIP || !clientrelease.IsSHA(pkg.SHA) ||
		body.Title == "" || len([]rune(body.Title)) > 100 || body.Notice == "" || len([]rune(body.Notice)) > 4000 {
		writeError(w, fail(400, "invalid_client_release", "请核对 ZIP 直链、摘要、大小与发布公告"), "")
		return
	}
	certificate, err := os.ReadFile(s.config.LauncherCertificate)
	if err != nil {
		writeError(w, fail(503, "release_certificate_unavailable", "发布签名证书不可用"), "")
		return
	}
	_, digest, err := clientrelease.VerifyManifest(pkg.Envelope, certificate)
	if err != nil {
		writeError(w, fail(400, "client_release_signature", err.Error()), "")
		return
	}
	hash := sha256.Sum256([]byte(digest + "\n" + pkg.SHA + "\n" + pkg.URL + "\n" + pkg.RepairURL + "\n" + body.Title + "\n" + body.Notice))
	id := hex.EncodeToString(hash[:])[:24]
	s.mutateGameData(w, r, body, "客户端发布", "client.release.import", id, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		section := clientReleasePrefix + id
		record, err := readClientRelease(ctx, tx, section)
		if err == nil {
			return record, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		record = clientrelease.Record{ID: id, State: "imported", Created: gameStamp(),
			Title: body.Title, Notice: body.Notice, Package: pkg}
		return record, setGameConfigForBackend(ctx, tx, section, record, s.config.usesMySQL())
	})
}

func (s *Service) listClientReleases(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.db.QueryContext(r.Context(), "SELECT value FROM gmkit_config WHERE SUBSTR(section,1,?)=?", len(clientReleasePrefix), clientReleasePrefix)
	if err != nil {
		writeError(w, err, "")
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var value string
		var record clientrelease.Record
		if err = rows.Scan(&value); err == nil {
			err = json.Unmarshal([]byte(value), &record)
		}
		if err != nil {
			writeError(w, err, "")
			return
		}
		items = append(items, map[string]any{"id": record.ID, "state": record.State, "title": record.Title,
			"created": record.Created, "checked": record.Checked, "trial": record.Trial, "published": record.Published, "paused": record.Paused})
	}
	if err = rows.Err(); err != nil {
		writeError(w, err, "")
		return
	}
	write(w, 200, adminapi.Envelope{OK: true, Data: items})
}

func (s *Service) getClientRelease(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := hex.DecodeString(id); len(id) != 24 || err != nil {
		writeError(w, fail(400, "invalid_client_release", "发布记录编号无效"), "")
		return
	}
	record, err := readClientRelease(r.Context(), s.store.db, clientReleasePrefix+id)
	if errors.Is(err, sql.ErrNoRows) {
		err = fail(404, "client_release_not_found", "发布记录不存在")
	}
	if err != nil {
		writeError(w, err, "")
		return
	}
	write(w, 200, adminapi.Envelope{OK: true, Data: record})
}

func (s *Service) changeClientRelease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID        string `json:"id"`
		Action    string `json:"action"`
		Size      int64  `json:"zip_bytes,omitempty"`
		SHA       string `json:"zip_sha256,omitempty"`
		Confirmed bool   `json:"confirmed,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		writeError(w, err, "")
		return
	}
	if _, err := hex.DecodeString(body.ID); len(body.ID) != 24 || err != nil {
		writeError(w, fail(400, "invalid_client_release", "请选择导入后的发布记录"), "")
		return
	}
	s.mutateGameData(w, r, body, "客户端发布", "client.release."+body.Action, body.ID, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		section := clientReleasePrefix + body.ID
		record, err := readClientRelease(ctx, tx, section)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fail(404, "client_release_not_found", "发布记录不存在")
		}
		if err != nil {
			return nil, err
		}
		channel := ""
		now := gameStamp()
		conflict := fail(409, "client_release_state", "发布状态或验证结果发生变化，请刷新发布记录")
		switch body.Action {
		case "check":
			if record.State != "imported" || record.Package.Size != body.Size || record.Package.SHA != body.SHA {
				return nil, conflict
			}
			record.State, record.Checked = "verified", now
		case "trial":
			if record.State != "verified" {
				return nil, conflict
			}
			record.State, record.Trial, channel = "trial", now, "isolation"
		case "publish":
			if !body.Confirmed || record.State != "trial" {
				return nil, conflict
			}
			trial, err := readClientRelease(ctx, tx, clientChannelPrefix+"isolation")
			if err != nil || trial.ID != record.ID || trial.State != "trial" {
				return nil, conflict
			}
			target, _, err := clientrelease.ReadManifest(record.Package.Envelope)
			if err != nil {
				return nil, err
			}
			if !sameClientReleasePVF(ctx, tx, target.PVF) {
				return nil, fail(409, "client_release_pvf", "先核对现役游戏资源与本次清单的 PVF 摘要")
			}
			if err = checkClientReleaseTransition(ctx, tx, target); err != nil {
				return nil, err
			}
			before, err := readClientRelease(ctx, tx, clientChannelPrefix+"production")
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if err = checkClientReleaseLink(ctx, tx, before, record.Package); err != nil {
				return nil, err
			}
			record.Previous = before.ID
			// Legacy imports may carry an explicit announcement. URL-only jobs leave announcements to the GM announcement page.
			if record.Notice != "" {
				date := time.Now().In(time.FixedZone("CST-90US", 8*60*60)).Format("2006-01-02")
				if _, err := tx.ExecContext(ctx, "INSERT INTO gmkit_notices(title,body,date,enabled,sort_order) VALUES(?,?,?,?,?)",
					record.Title, record.Notice, date, 1, 0); err != nil {
					return nil, err
				}
			}
			record.State, record.Published, channel = "published", now, "production"
		case "pause":
			switch record.State {
			case "trial":
				channel = "isolation"
			case "published":
				channel = "production"
			default:
				return nil, conflict
			}
			active, err := readClientRelease(ctx, tx, clientChannelPrefix+channel)
			if err != nil || active.ID != record.ID {
				return nil, conflict
			}
			record.State, record.Paused = "paused", now
		default:
			return nil, fail(400, "invalid_client_release_action", "不支持的发布操作")
		}
		mysql := s.config.usesMySQL()
		if channel != "" {
			if err = setGameConfigForBackend(ctx, tx, clientChannelPrefix+channel, record, mysql); err != nil {
				return nil, err
			}
		}
		return record, setGameConfigForBackend(ctx, tx, section, record, mysql)
	})
}

func checkClientReleaseLink(ctx context.Context, db rowQuerier, prior clientrelease.Record, next clientrelease.Package) error {
	seen := map[string]bool{}
	for prior.ID != "" && len(seen) < 64 {
		if seen[prior.ID] {
			return fail(409, "client_release_chain", "更新顺序异常，请核对正式发布记录")
		}
		if prior.Package.URL == next.URL && prior.Package.SHA != next.SHA {
			return fail(409, "client_release_link_reused", "此直链已供历史更新包使用，请为新的 ZIP 保留独立直链")
		}
		seen[prior.ID] = true
		if prior.Previous == "" {
			break
		}
		var err error
		prior, err = readClientRelease(ctx, db, clientReleasePrefix+prior.Previous)
		if err != nil {
			return err
		}
	}
	return nil
}

func checkClientReleaseTransition(ctx context.Context, db rowQuerier, next clientrelease.Target) error {
	prior, err := readClientRelease(ctx, db, clientChannelPrefix+"production")
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := checkClientReleaseDelta(prior, next); err != nil {
		return err
	}
	// Some players already installed the paused package and others never received it.
	// A fix must cover both file states before the paused package can be skipped.
	seen := map[string]bool{prior.ID: true}
	for prior.State == "paused" && prior.Previous != "" {
		if seen[prior.Previous] || len(seen) == 64 {
			return fail(409, "client_release_chain", "更新顺序异常，请核对正式发布记录")
		}
		seen[prior.Previous] = true
		prior, err = readClientRelease(ctx, db, clientReleasePrefix+prior.Previous)
		if err != nil {
			return err
		}
		if err = checkClientReleaseDelta(prior, next); err != nil {
			return err
		}
	}
	return nil
}

func checkClientReleaseDelta(prior clientrelease.Record, next clientrelease.Target) error {
	old, _, err := clientrelease.ReadManifest(prior.Package.Envelope)
	if err != nil {
		return err
	}
	nextFiles := map[string]clientrelease.File{}
	members := map[string]bool{}
	for _, file := range next.Files {
		nextFiles[file.Path] = file
	}
	for _, name := range next.Members {
		members[name] = true
	}
	oldFiles := map[string]clientrelease.File{}
	for _, file := range old.Files {
		oldFiles[file.Path] = file
		if _, ok := nextFiles[file.Path]; !ok {
			return fail(409, "client_release_dropped_file", "本次清单遗漏已发布的受管文件："+file.Path)
		}
	}
	for name, goal := range nextFiles {
		if before := oldFiles[name]; before != goal && !members[name] {
			return fail(409, "client_release_missing_delta", "本次 ZIP 未覆盖变更文件："+name)
		}
	}
	return nil
}

func sameClientReleasePVF(ctx context.Context, db rowQuerier, expected string) bool {
	var digest string
	err := db.QueryRowContext(ctx, "SELECT r.file_sha256 FROM gmkit_pvf_current c JOIN gmkit_pvf_releases r ON r.id=c.release_id WHERE c.slot=1 AND r.enabled=1").Scan(&digest)
	return err == nil && digest == expected
}

func (l *launcherService) redirectClientRepair(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	channel := l.manager.config.ClientReleaseChannel
	if channel == "" {
		channel = "production"
	}
	if channel != "production" && channel != "isolation" {
		http.Error(w, "客户端发布渠道配置无效", http.StatusServiceUnavailable)
		return
	}
	record, err := readClientRelease(r.Context(), l.accountsDatabase(), clientChannelPrefix+channel)
	if err != nil || record.Package.RepairURL == "" || !validSharedPVFURL(record.Package.RepairURL) {
		http.Error(w, "完整修复包地址暂未启用", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, record.Package.RepairURL, http.StatusTemporaryRedirect)
}

func (l *launcherService) activeClientRelease(ctx context.Context, after string) (any, error) {
	channel := l.manager.config.ClientReleaseChannel
	if channel == "" {
		channel = "production"
	}
	if channel != "production" && channel != "isolation" {
		return nil, fail(503, "CLIENT_RELEASE_CHANNEL", "客户端发布渠道配置无效")
	}
	db := l.accountsDatabase()
	record, err := readClientRelease(ctx, db, clientChannelPrefix+channel)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{"channel": channel, "status": "unconfigured"}, nil
	}
	if err != nil {
		return nil, err
	}
	target, _, err := clientrelease.ReadManifest(record.Package.Envelope)
	if err != nil {
		return nil, err
	}
	if !sameClientReleasePVF(ctx, db, target.PVF) {
		return nil, fail(503, "CLIENT_RELEASE_PVF", "客户端清单与当前游戏版本不一致，请稍后重试")
	}
	step, remaining, err := nextClientRelease(ctx, db, channel, record, after)
	if err != nil {
		return nil, err
	}
	return map[string]any{"channel": channel, "status": step.State, "id": step.ID, "package": step.Package,
		"latest_id": record.ID, "latest_pvf_sha256": target.PVF, "pending_count": remaining}, nil
}

func nextClientRelease(ctx context.Context, db rowQuerier, channel string, active clientrelease.Record, after string) (clientrelease.Record, int, error) {
	if after == active.ID {
		return active, 0, nil
	}
	if channel != "production" || after == "" || active.State == "paused" {
		return active, 1, nil
	}
	step := active
	remaining := 1
	seen := map[string]bool{active.ID: true}
	for previous := active.Previous; previous != "" && len(seen) < 64; {
		if previous == after {
			return step, remaining, nil
		}
		if seen[previous] {
			return active, 0, fail(503, "CLIENT_RELEASE_CHAIN", "正式更新记录的顺序异常")
		}
		seen[previous] = true
		record, err := readClientRelease(ctx, db, clientReleasePrefix+previous)
		if err != nil {
			return active, 0, err
		}
		if record.ID != previous || record.Published == "" {
			return active, 0, fail(503, "CLIENT_RELEASE_CHAIN", "正式更新记录不完整")
		}
		if record.State == "published" {
			step = record
			remaining++
		}
		previous = record.Previous
	}
	// A player without a known managed baseline uses the current cumulative package.
	return active, 1, nil
}
