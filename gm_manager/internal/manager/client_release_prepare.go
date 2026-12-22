package manager

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"time"

	"newadmin/internal/adminapi"
	"newadmin/internal/clientrelease"
)

// The GM desktop reads the direct link. The gateway only authenticates and stores the resulting release metadata.
func (s *Service) decodeVerifiedClientPackage(w http.ResponseWriter, r *http.Request) (clientrelease.Package, string, error) {
	var pkg clientrelease.Package
	if err := decode(w, r, &pkg); err != nil {
		return pkg, "", err
	}
	if pkg.URL == "" || !validSharedPVFURL(pkg.URL) || pkg.RepairURL != "" ||
		pkg.Size <= 0 || pkg.Size > clientrelease.MaxZIP || !clientrelease.IsSHA(pkg.SHA) {
		return pkg, "", fail(400, "invalid_client_release", "请核对更新包直链、大小和 SHA-256")
	}
	certificate, err := os.ReadFile(s.config.LauncherCertificate)
	if err != nil {
		return pkg, "", fail(503, "release_certificate_unavailable", "发布签名证书不可用")
	}
	_, digest, err := clientrelease.VerifyManifest(pkg.Envelope, certificate)
	if err != nil {
		return pkg, "", fail(400, "client_release_signature", err.Error())
	}
	return pkg, digest, nil
}

func (s *Service) verifyClientReleasePackage(w http.ResponseWriter, r *http.Request) {
	req := r.Header.Get("Idempotency-Key")
	_, digest, err := s.decodeVerifiedClientPackage(w, r)
	if err != nil {
		writeError(w, err, req)
		return
	}
	write(w, http.StatusOK, adminapi.Envelope{OK: true, RequestID: req, Data: map[string]string{"manifest_sha256": digest}})
}

func (s *Service) prepareVerifiedClientRelease(w http.ResponseWriter, r *http.Request) {
	pkg, signed, err := s.decodeVerifiedClientPackage(w, r)
	if err != nil {
		writeError(w, err, r.Header.Get("Idempotency-Key"))
		return
	}
	digest := sha256.Sum256([]byte(signed + "\n" + pkg.SHA + "\n" + pkg.URL))
	id := hex.EncodeToString(digest[:])[:24]
	s.mutateGameData(w, r, pkg, "客户端发布", "client.release.prepare", id, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		section := clientReleasePrefix + id
		before, err := readClientRelease(ctx, tx, section)
		if err == nil && (before.State == "published" || before.State == "paused") {
			return before, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		now := gameStamp()
		if before.ID == "" {
			before = clientrelease.Record{ID: id, Created: now, Package: pkg,
				Title: "客户端更新 · " + time.Now().In(time.FixedZone("CST-90US", 8*3600)).Format("01-02 15:04")}
		}
		before.State, before.Checked, before.Trial = "trial", now, now
		mysql := s.config.usesMySQL()
		if err = setGameConfigForBackend(ctx, tx, section, before, mysql); err != nil {
			return nil, err
		}
		return before, setGameConfigForBackend(ctx, tx, clientChannelPrefix+"isolation", before, mysql)
	})
}

// Saving a verified link activates it for this gateway's configured player channel.
// The request contains signed metadata only. The GM desktop obtains and checks the ZIP.
func (s *Service) saveClientReleaseLink(w http.ResponseWriter, r *http.Request) {
	pkg, signed, err := s.decodeVerifiedClientPackage(w, r)
	if err != nil {
		writeError(w, err, r.Header.Get("Idempotency-Key"))
		return
	}
	target, _, err := clientrelease.ReadManifest(pkg.Envelope)
	if err != nil {
		writeError(w, fail(400, "client_release_manifest", "客户端目标清单无效"), r.Header.Get("Idempotency-Key"))
		return
	}
	channel := s.config.ClientReleaseChannel
	if channel == "" {
		channel = "production"
	}
	if channel != "production" && channel != "isolation" {
		writeError(w, fail(503, "client_release_channel", "客户端发布渠道配置无效"), r.Header.Get("Idempotency-Key"))
		return
	}
	digest := sha256.Sum256([]byte(signed + "\n" + pkg.SHA + "\n" + pkg.URL))
	id := hex.EncodeToString(digest[:])[:24]
	s.mutateGameData(w, r, pkg, "客户端发布", "client.release.save", id, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		activeKey := clientChannelPrefix + channel
		active, err := readClientRelease(ctx, tx, activeKey)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if active.ID == id {
			if active.State == "paused" {
				return nil, fail(409, "client_release_paused", "这份更新已暂停，请保存修正版的新直链")
			}
			return active, nil
		}
		if !sameClientReleasePVF(ctx, tx, target.PVF) {
			return nil, fail(409, "client_release_pvf", "签名 ZIP 的 PVF 与当前服务端登记不一致，请先核对服务端配套版本")
		}
		section := clientReleasePrefix + id
		next, err := readClientRelease(ctx, tx, section)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if next.State == "paused" || next.State == "published" {
			return nil, fail(409, "client_release_previous", "这份更新属于历史记录，请保存新的签名包直链")
		}
		now := gameStamp()
		if next.ID == "" {
			next = clientrelease.Record{ID: id, Created: now, Package: pkg,
				Title: "客户端更新 · " + time.Now().In(time.FixedZone("CST-90US", 8*3600)).Format("01-02 15:04")}
		}
		next.Checked = now
		if channel == "production" {
			if err = checkClientReleaseTransition(ctx, tx, target); err != nil {
				return nil, err
			}
			if err = checkClientReleaseLink(ctx, tx, active, pkg); err != nil {
				return nil, err
			}
			next.Previous, next.State, next.Published = active.ID, "published", now
		} else {
			next.State, next.Trial = "trial", now
		}
		mysql := s.config.usesMySQL()
		if err = setGameConfigForBackend(ctx, tx, section, next, mysql); err != nil {
			return nil, err
		}
		return next, setGameConfigForBackend(ctx, tx, activeKey, next, mysql)
	})
}
