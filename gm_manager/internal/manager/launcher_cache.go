package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

type launcherNoticeDocument struct {
	body []byte
	etag string
}
type launcherNoticeCache struct {
	mu        sync.Mutex
	document  launcherNoticeDocument
	refreshAt time.Time
}

func (l *launcherService) notices(ctx context.Context) (launcherNoticeDocument, error) {
	cache := &l.noticeCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Now().Before(cache.refreshAt) {
		return cache.document, nil
	}
	if err := ctx.Err(); err != nil {
		return launcherNoticeDocument{}, err
	}
	rows, err := l.loadNoticeRows(ctx)
	if err != nil {
		return launcherNoticeDocument{}, err
	}
	body, err := json.Marshal(rows)
	if err != nil {
		return launcherNoticeDocument{}, err
	}
	body = append(body, '\n')
	sum := sha256.Sum256(body)
	cache.document = launcherNoticeDocument{body: body, etag: "\"" + hex.EncodeToString(sum[:]) + "\""}
	cache.refreshAt = time.Now().Add(3 * time.Second)
	return cache.document, nil
}

func writeLauncherNotice(w http.ResponseWriter, r *http.Request, doc launcherNoticeDocument) {
	w.Header().Set("ETag", doc.etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	for _, value := range r.Header.Values("If-None-Match") {
		for _, tag := range strings.Split(value, ",") {
			tag = strings.TrimSpace(tag)
			if tag == "*" || strings.TrimPrefix(tag, "W/") == doc.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc.body)
}

type launcherPatchSignatureCache struct {
	mu        sync.Mutex
	digest    [sha256.Size]byte
	payload   string
	signature string
}

func (l *launcherService) signedLauncherPatches(patches map[string]any) (map[string]string, error) {
	body, err := json.Marshal(patches)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(body)
	cache := &l.patchSignatures
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.signature == "" || digest != cache.digest {
		signed, err := l.sign("patches", json.RawMessage(body))
		if err != nil {
			return nil, err
		}
		cache.digest, cache.payload, cache.signature = digest, signed["payload"], signed["signature"]
	}
	return map[string]string{"payload": cache.payload, "signature": cache.signature}, nil
}
