package manager

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"newadmin/internal/adminapi"
)

// The PVF registry uses the same database and write gate as the game.
type mySQLPVFRegistry struct {
	db *sql.DB
}

func (registry *mySQLPVFRegistry) publishingConfig(ctx context.Context) (adminapi.ConfigEntry, error) {
	tx, err := registry.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return adminapi.ConfigEntry{}, err
	}
	defer tx.Rollback()
	entry, err := readConfig(ctx, tx, "publishing")
	if err != nil {
		return entry, err
	}
	entry.Value, err = publishingFromRegistry(ctx, tx)
	entry.DatabaseCommitted = true
	return entry, err
}

// Preserve the native Python registry's limits on URLs that enter the shared
// publication receipt. SQLite keeps its existing validation in the handler.
func validSharedPVFURL(raw string) bool {
	if utf8.RuneCountInString(raw) > 4096 || !validPublicURL(raw) {
		return false
	}
	if raw == "" {
		return true
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		return err == nil && value != 0
	}
	return true
}

func (registry *mySQLPVFRegistry) publish(ctx context.Context, requestID string, body pvfRelease) (adminapi.Envelope, int, error) {
	var reply adminapi.Envelope
	if len(requestID) < 1 || len(requestID) > 128 || strings.ContainsAny(requestID, "\r\n\x00") {
		return reply, 0, fail(400, "request_id_required", "操作必须带有效请求编号")
	}
	if !validSharedPVFURL(body.URL) || !validSharedPVFURL(body.ClientURL) {
		return reply, 0, fail(400, "invalid_pvf_release", "发布地址不符合共用登记库的 HTTPS 地址要求")
	}
	registryFields := map[string]any{
		"pvf_version": body.Version, "file_sha256": body.SHA, "key_set": body.Key,
		"download_url": body.URL, "client_download_url": body.ClientURL, "enabled": body.Enabled,
	}
	if body.LauncherSHA != "" {
		registryFields["launcher_sha256"] = body.LauncherSHA
	}
	registryJSON, err := launcherPythonJSON(registryFields)
	if err != nil {
		return reply, 0, err
	}
	registryDigest := sha256.Sum256(registryJSON)
	registryFingerprint := hex.EncodeToString(registryDigest[:])
	goJSON, err := json.Marshal(body)
	if err != nil {
		return reply, 0, err
	}
	goDigest := sha256.Sum256(append([]byte("POST /manage/v1/pvf/releases\n"), goJSON...))
	goFingerprint := hex.EncodeToString(goDigest[:])
	status := http.StatusOK
	err = mySQLWriteTransaction(ctx, registry.db, func(tx *sql.Tx) error {
		prior, exists, err := readRequest(ctx, tx, requestID)
		if err != nil {
			return err
		}
		if exists {
			if prior.Fingerprint != goFingerprint {
				return fail(409, "request_conflict", "请求编号已用于其他内容")
			}
			reply, status = prior.Reply, prior.Status
			return nil
		}

		var priorDigest, priorResult string
		err = tx.QueryRowContext(ctx, "SELECT fingerprint,result FROM gmkit_pvf_publish_receipts WHERE request_id=?", requestID).Scan(&priorDigest, &priorResult)
		if err == nil {
			if priorDigest != registryFingerprint {
				return fail(409, "request_conflict", "请求编号已用于其他内容")
			}
			var saved struct {
				ID int64 `json:"id"`
			}
			if err = json.Unmarshal([]byte(priorResult), &saved); err != nil || saved.ID < 1 {
				return errors.New("invalid shared PVF receipt")
			}
			reply = adminapi.Envelope{OK: true, Data: pvfPublishReceipt(requestID, saved.ID, body.Enabled), RequestID: requestID}
			return nil
		}
		if err != sql.ErrNoRows {
			return err
		}

		id, err := persistPVFRelease(ctx, tx, body, true)
		if err != nil {
			return err
		}
		if err = persistPVFLauncher(ctx, tx, body, true); err != nil {
			return err
		}
		configJSON := jsonText(map[string]any{"update_url": body.URL, "client_url": body.ClientURL})
		if _, err = tx.ExecContext(ctx, "INSERT INTO gmkit_config(section,value) VALUES('gm_manager.publishing',?) ON DUPLICATE KEY UPDATE value=?", configJSON, configJSON); err != nil {
			return err
		}
		priorConfig, err := readConfig(ctx, tx, "publishing")
		if err != nil {
			return err
		}
		revision, updated := priorConfig.Revision+1, metadataTime(time.Now())
		if _, err = tx.ExecContext(ctx, "INSERT INTO manager_config(section,revision,value_json,updated_at) VALUES('publishing',?,?,?) ON DUPLICATE KEY UPDATE revision=?,value_json=?,updated_at=?",
			revision, configJSON, updated, revision, configJSON, updated); err != nil {
			return err
		}
		reply = adminapi.Envelope{OK: true, Data: pvfPublishReceipt(requestID, id, body.Enabled), RequestID: requestID}
		if err = saveRequest(ctx, tx, requestID, savedRequest{Fingerprint: goFingerprint, Status: status, Reply: reply}, false); err != nil {
			return err
		}
		if err = appendAudit(ctx, tx, "PVF管理", "pvf.publish", body.Version, "管理服务已保存", requestID, "数据库提交；游戏客户端刷新状态由回执单独说明"); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO gmkit_audit(action,summary,actor,request_id,outcome,created_at) VALUES(?,?,?,?,?,?)", "pvf.publish", body.Version, "go-gm-manager", requestID, "database_committed", gameStamp()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO gmkit_pvf_publish_receipts(request_id,fingerprint,result) VALUES(?,?,?)", requestID, registryFingerprint, jsonText(map[string]int64{"id": id}))
		return err
	})
	if err != nil {
		var apiErr *apiFailure
		if errors.As(err, &apiErr) {
			return adminapi.Envelope{}, 0, err
		}
		return adminapi.Envelope{}, 0, fail(503, "pvf_registry_unavailable", "PVF 登记未完成，请保留原请求编号")
	}
	return reply, status, nil
}
