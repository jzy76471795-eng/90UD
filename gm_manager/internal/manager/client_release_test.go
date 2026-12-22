package manager

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"newadmin/internal/clientrelease"
)

func TestManagedClientReleaseLifecycle(t *testing.T) {
	s, server, _, _ := directFixture(t)
	runClientReleaseLifecycle(t, s, server)
}

func runClientReleaseLifecycle(t *testing.T, s *Service, server *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	source := setupPVFQASource(t, s)
	if s.config.MySQLRehearsal != nil {
		path := s.pvfSourcePath()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(pvfQASource), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pvf := strings.Repeat("1", 64)
	callOK := func(method, path, request string, body any, expected int) map[string]any {
		t.Helper()
		status, reply := call(t, server, method, path, request, body)
		if status != expected {
			t.Fatalf("%s %s got %d want %d: %v", method, path, status, expected, reply)
		}
		return reply
	}
	callOK(http.MethodPost, "/manage/v1/pvf/releases", "initial-pvf", map[string]any{
		"pvf_version": "baseline", "file_sha256": pvf, "key_set": strings.Repeat("2", 96), "download_url": "https://example.test/legacy.zip",
		"client_download_url": "", "source_sha256": source, "enabled": true, "confirm": true,
	}, 200)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	s.config.LauncherCertificate = filepath.Join(t.TempDir(), "release-test.pem")
	if err := os.WriteFile(s.config.LauncherCertificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	target := clientrelease.Target{Schema: 3, Version: "r-generated", PVF: pvf, Exe: strings.Repeat("3", 64),
		Files: []clientrelease.File{
			{Path: "Script.pvf", Size: 100, SHA: pvf},
			{Path: clientrelease.Launcher, Size: 100, SHA: strings.Repeat("4", 64)},
			{Path: clientrelease.Assist, Size: 100, SHA: strings.Repeat("5", 64)},
			{Path: clientrelease.Tooltip, Size: 100, SHA: strings.Repeat("6", 64)},
			{Path: "ImagePacks2/patch.npk", Size: 100, SHA: strings.Repeat("7", 64)},
		}, Members: []string{"ImagePacks2/patch.npk"}}
	payload, _ := json.Marshal(target)
	digest := sha256.Sum256(payload)
	message := sha256.Sum256(append([]byte("90US-UPDATE-V1\x00resources\x00"), digest[:]...))
	signature, err := rsa.SignPSS(rand.Reader, key, crypto.SHA256, message[:], &rsa.PSSOptions{SaltLength: 32, Hash: crypto.SHA256})
	if err != nil {
		t.Fatal(err)
	}
	pkg := clientrelease.Package{Envelope: clientrelease.Envelope{Payload: base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(signature)}, URL: "https://example.test/update.zip", RepairURL: "https://example.test/full-repair.zip",
		Size: 4096, SHA: strings.Repeat("a", 64)}
	body := map[string]any{"package": pkg, "title": "隔离客户端发布", "notice": "测试通过后启用。"}
	bad := pkg
	bad.Envelope.Signature = base64.StdEncoding.EncodeToString(make([]byte, 256))
	callOK("POST", clientReleaseAdmin+"/import", "bad-import", map[string]any{"package": bad, "title": "签名不对", "notice": "禁止导入"}, 400)
	record := callOK("POST", clientReleaseAdmin+"/import", "good-import", body, 200)["data"].(map[string]any)
	id := record["id"].(string)
	if len(id) != 24 || record["state"] != "imported" {
		t.Fatal(record)
	}
	callOK("GET", clientReleaseAdmin+"/"+id, "", nil, 200)
	callOK("POST", clientReleaseAdmin+"/action", "premature", map[string]any{"id": id, "action": "publish", "confirmed": true}, 409)
	callOK("POST", clientReleaseAdmin+"/action", "bad-length", map[string]any{"id": id, "action": "check", "zip_bytes": 10, "zip_sha256": pkg.SHA}, 409)
	callOK("POST", clientReleaseAdmin+"/action", "verified", map[string]any{"id": id, "action": "check", "zip_bytes": pkg.Size, "zip_sha256": pkg.SHA}, 200)
	callOK("POST", clientReleaseAdmin+"/action", "trial", map[string]any{"id": id, "action": "trial"}, 200)
	l := &launcherService{manager: s}
	current := func(channel, state string) {
		s.config.ClientReleaseChannel = channel
		req := httptest.NewRequest("GET", "https://127.0.0.1"+clientReleasePlayer, nil)
		out := httptest.NewRecorder()
		l.ServeHTTP(out, req)
		var value map[string]any
		if err := json.Unmarshal(out.Body.Bytes(), &value); err != nil || out.Code != 200 || value["status"] != state {
			t.Fatalf("status %s: HTTP %d: %v %v", state, out.Code, value, err)
		}
	}
	current("isolation", "trial")
	current("production", "unconfigured")
	callOK("POST", clientReleaseAdmin+"/action", "enable", map[string]any{"id": id, "action": "publish", "confirmed": true}, 200)
	current("production", "published")
	current("isolation", "trial")
	callOK("POST", clientReleaseAdmin+"/action", "pause", map[string]any{"id": id, "action": "pause"}, 200)
	current("production", "paused")
	request := httptest.NewRequest("GET", "https://127.0.0.1/launcher/v1/client-repair", nil)
	response := httptest.NewRecorder()
	l.ServeHTTP(response, request)
	if response.Code != http.StatusTemporaryRedirect || response.Header().Get("Location") != pkg.RepairURL {
		t.Fatal("stable repair entry was not available in paused state")
	}
	dropped := target
	dropped.Files = append([]clientrelease.File(nil), target.Files[:len(target.Files)-1]...)
	if err = checkClientReleaseTransition(ctx, s.store.db, dropped); err == nil {
		t.Fatal("previous managed file could be removed without detection")
	}
	delta := target
	delta.Files = append([]clientrelease.File(nil), target.Files...)
	delta.Files[len(delta.Files)-1].SHA = strings.Repeat("8", 64)
	delta.Members = []string{clientrelease.Launcher}
	if err = checkClientReleaseTransition(ctx, s.store.db, delta); err == nil {
		t.Fatal("release forgot to include a changed file in its ZIP")
	}
	delta.Members = []string{"ImagePacks2/patch.npk"}
	if err = checkClientReleaseTransition(ctx, s.store.db, delta); err != nil {
		t.Fatalf("valid forward release cannot follow a paused one: %v", err)
	}
	callOK("POST", clientReleaseAdmin+"/action", "no-reactivate", map[string]any{"id": id, "action": "publish", "confirmed": true}, 409)
	if number(t, s.store.db, "SELECT count(*) FROM gmkit_notices WHERE title='隔离客户端发布'") != 1 {
		t.Fatal("announcement was not added once")
	}
}
