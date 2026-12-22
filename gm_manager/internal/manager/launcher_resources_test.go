package manager

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLauncherResourceUpdateRequiresActiveDigestAndTLS(t *testing.T) {
	l, _, _ := launcherFixture(t)
	l.manager.config.ServerRoot = t.TempDir()
	const pvf = "PVF-raw-content"
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte(pvf)))
	for _, sql := range []string{
		"DELETE FROM gmkit_pvf_current",
		"INSERT INTO gmkit_pvf_releases (pvf_version,file_sha256,key_set,download_url,client_download_url,enabled,created_at,updated_at) VALUES ('resource-test','" + pin + "','','','',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)",
		"INSERT INTO gmkit_pvf_current(slot,release_id) SELECT 1,id FROM gmkit_pvf_releases WHERE pvf_version='resource-test'",
	} {
		if _, err := l.manager.store.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	folder := filepath.Join(l.manager.config.ServerRoot, "server_proto", "resources", "launcher")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	const automatic, manual, incremental = "PK\x03\x04auto", "PK\x03\x04manual", "PK\x03\x04delta"
	oldPin := strings.Repeat("b", 64)
	for name, raw := range map[string]string{
		pin + ".zip": automatic, pin + ".manual.zip": manual,
		pin + ".incremental.zip": incremental, pin + ".pvf": pvf,
		oldPin + ".zip": automatic, "unpublished.zip": automatic,
	} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	request := func(scheme, method, name, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, scheme+"://127.0.0.1"+launcherResourcePrefix+name, nil)
		r.Header.Set("Range", byteRange)
		w := httptest.NewRecorder()
		l.ServeHTTP(w, r)
		return w
	}
	routes := []struct{ name, content, contentType, downloadName string }{
		{pin + ".zip", automatic, "application/zip", "90US-update.zip"},
		{"current.zip", automatic, "application/zip", "90US-update.zip"},
		{"manual.zip", manual, "application/zip", "90US-client.zip"},
		{"incremental.zip", incremental, "application/zip", "90US-client-incremental.zip"},
		{"Script.pvf", pvf, "application/octet-stream", "Script.pvf"},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			got := request("https", "GET", route.name, "")
			if got.Code != http.StatusOK || got.Body.String() != route.content ||
				got.Header().Get("Content-Type") != route.contentType ||
				got.Header().Get("Content-Disposition") != "attachment; filename="+route.downloadName ||
				got.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("GET status %d headers %v body %q", got.Code, got.Header(), got.Body.String())
			}
			got = request("https", "HEAD", route.name, "")
			if got.Code != http.StatusOK || got.Body.Len() != 0 ||
				got.Header().Get("Content-Length") != strconv.Itoa(len(route.content)) {
				t.Fatalf("HEAD status %d headers %v body %q", got.Code, got.Header(), got.Body.String())
			}
			got = request("https", "GET", route.name, "bytes=0-3")
			if got.Code != http.StatusPartialContent || got.Body.String() != route.content[:4] ||
				got.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-3/%d", len(route.content)) {
				t.Fatalf("Range status %d headers %v body %q", got.Code, got.Header(), got.Body.String())
			}
			if got = request("http", "GET", route.name, ""); got.Code != http.StatusUpgradeRequired {
				t.Fatalf("insecure GET status %d", got.Code)
			}
		})
	}
	for _, name := range []string{oldPin + ".zip", "unpublished.zip", pin + ".manual.zip", pin + ".incremental.zip", pin + ".pvf", "../manual.zip"} {
		if got := request("https", "GET", name, ""); got.Code != http.StatusNotFound {
			t.Fatalf("unpublished path %q status %d", name, got.Code)
		}
	}
	if _, err := l.manager.store.db.Exec("UPDATE gmkit_pvf_releases SET enabled=0 WHERE pvf_version='resource-test'"); err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		if got := request("https", "GET", route.name, ""); got.Code != http.StatusNotFound {
			t.Fatalf("disabled release %q status %d", route.name, got.Code)
		}
	}
	if _, err := l.manager.store.db.Exec("UPDATE gmkit_pvf_releases SET enabled=1 WHERE pvf_version='resource-test'"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < cap(l.downloads); i++ {
		l.downloads <- struct{}{}
	}
	if got := request("https", "GET", pin+".zip", ""); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("overloaded request status %d", got.Code)
	}
}
