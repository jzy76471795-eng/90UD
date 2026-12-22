package manager

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLauncherNoticeValidatorPreservesLegacyBody(t *testing.T) {
	l, _, _ := launcherFixture(t)
	if _, err := l.manager.store.db.Exec("DELETE FROM gmkit_notices"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.manager.store.db.Exec("INSERT INTO gmkit_notices(title,body,date,enabled,sort_order) VALUES(?,?,?,?,?)", "更新", "原公告", "2026-12-16", 1, 0); err != nil {
		t.Fatal(err)
	}
	handler := l.manager.launcherTraffic.observe(l)
	fetch := func(path, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://localhost"+path, nil)
		req.Header.Set("If-None-Match", etag)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	path := "/launcher/v1/notices"
	first := fetch(path, "")
	tag := first.Header().Get("ETag")
	if first.Code != 200 || tag == "" || !strings.Contains(first.Body.String(), "原公告") {
		t.Fatal(first.Code, first.Body.String())
	}
	nothing := fetch(path, "\"other\", W/"+tag)
	if nothing.Code != 304 || nothing.Body.Len() != 0 || nothing.Header().Get("ETag") != tag {
		t.Fatal(nothing.Code, nothing.Body.String())
	}
	if _, err := l.manager.store.db.Exec("UPDATE gmkit_notices SET body=?", "新公告"); err != nil {
		t.Fatal(err)
	}
	l.noticeCache.refreshAt = time.Time{}
	second := fetch(path, tag)
	if second.Code != 200 || second.Header().Get("ETag") == tag || !strings.Contains(second.Body.String(), "新公告") {
		t.Fatal(second.Code, second.Body.String())
	}
	legacy := fetch(path, "")
	if legacy.Code != 200 || legacy.Body.String() != second.Body.String() {
		t.Fatal(legacy.Code)
	}
	row := l.manager.launcherTraffic.rows[path]
	if row.Requests != 4 || row.NotModified != 1 || row.BodyBytes != uint64(first.Body.Len()+second.Body.Len()+legacy.Body.Len()) {
		t.Fatal(row)
	}
	if got := fetch("/manage/v1/launcher-traffic", ""); got.Code != 404 {
		t.Fatal(got.Code)
	}
	request := httptest.NewRequest(http.MethodGet, "https://localhost/manage/v1/launcher-traffic", nil)
	out := httptest.NewRecorder()
	l.manager.Handler().ServeHTTP(out, request)
	if out.Code != 401 {
		t.Fatal(out.Code)
	}
	request.Header.Set("Authorization", "Bearer "+l.manager.config.Token)
	out = httptest.NewRecorder()
	l.manager.Handler().ServeHTTP(out, request)
	if out.Code != 200 || !strings.Contains(out.Body.String(), "not_modified") {
		t.Fatal(out.Code, out.Body.String())
	}
}

func TestLauncherPatchSignatureReuseTracksManifestContent(t *testing.T) {
	l, _, _ := launcherFixture(t)
	first, err := l.signedLauncherPatches(map[string]any{"revision": 1, "items": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := l.signedLauncherPatches(map[string]any{"items": []any{}, "revision": 1})
	if err != nil || repeat["signature"] != first["signature"] {
		t.Fatal("unchanged manifest signature changed", err)
	}
	original := repeat["payload"]
	first["payload"] = ""
	again, err := l.signedLauncherPatches(map[string]any{"revision": 1, "items": []any{}})
	if err != nil || again["payload"] != original {
		t.Fatal("caller changed cache", err)
	}
	newer, err := l.signedLauncherPatches(map[string]any{"revision": 2, "items": []any{}})
	if err != nil || newer["signature"] == repeat["signature"] {
		t.Fatal("changed manifest reused signature", err)
	}
	raw, err := base64.StdEncoding.DecodeString(newer["payload"])
	if err != nil || !strings.Contains(string(raw), "\"revision\":2") {
		t.Fatal(string(raw), err)
	}
}
