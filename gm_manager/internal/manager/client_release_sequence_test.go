package manager

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"newadmin/internal/clientrelease"
)

func TestURLOnlyClientReleasePreservesPublicationOrder(t *testing.T) {
	s, admin, _, _ := directFixture(t)
	runURLOnlyClientReleaseSequence(t, s, admin)
}

func runURLOnlyClientReleaseSequence(t *testing.T, s *Service, admin *httptest.Server) {
	t.Helper()
	clientPVF := strings.Repeat("1", 64)
	const launcher = "90US 登录器.exe"
	const npk = "ImagePacks2/sequence.npk"
	beforeNotices := number(t, s.store.db, "SELECT count(*) FROM gmkit_notices")
	source := setupPVFQASource(t, s)
	if s.config.MySQLRehearsal != nil {
		p := s.pvfSourcePath()
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(pvfQASource), 0600); err != nil {
			t.Fatal(err)
		}
	}
	result := func(method, path, id string, body any, expected int) map[string]any {
		t.Helper()
		status, doc := call(t, admin, method, path, id, body)
		if status != expected {
			t.Fatalf("%s %s got %d want %d: %v", method, path, status, expected, doc)
		}
		return doc
	}
	result("POST", "/manage/v1/pvf/releases", "chain-pvf", map[string]any{
		"pvf_version": "initial", "file_sha256": clientPVF, "key_set": strings.Repeat("2", 96),
		"download_url": "https://example.test/legacy.zip", "client_download_url": "", "source_sha256": source,
		"enabled": true, "confirm": true,
	}, 200)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	s.config.LauncherCertificate = filepath.Join(t.TempDir(), "release.pem")
	if err := os.WriteFile(s.config.LauncherCertificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	prepare := func(step int) string {
		t.Helper()
		stable := strings.Repeat("c", 64)
		target := clientrelease.Target{Schema: 3, Version: fmt.Sprintf("auto-%d", step), PVF: clientPVF, Exe: stable,
			Files: []clientrelease.File{
				{Path: "Script.pvf", Size: 10, SHA: clientPVF},
				{Path: launcher, Size: 10, SHA: stable},
				{Path: clientrelease.Assist, Size: 10, SHA: stable},
				{Path: clientrelease.Tooltip, Size: 10, SHA: stable},
				{Path: npk, Size: 10, SHA: fmt.Sprintf("%064x", step)},
			}, Members: []string{npk}}
		raw, _ := json.Marshal(target)
		digest := sha256.Sum256(raw)
		message := sha256.Sum256(append([]byte("90US-UPDATE-V1\x00resources\x00"), digest[:]...))
		signed, err := rsa.SignPSS(rand.Reader, key, crypto.SHA256, message[:], &rsa.PSSOptions{SaltLength: 32, Hash: crypto.SHA256})
		if err != nil {
			t.Fatal(err)
		}
		pkg := clientrelease.Package{URL: fmt.Sprintf("https://example.test/%d.zip", step), Size: 1024,
			SHA: fmt.Sprintf("%064x", step), Envelope: clientrelease.Envelope{Payload: base64.StdEncoding.EncodeToString(raw), Signature: base64.StdEncoding.EncodeToString(signed)}}
		result("POST", clientReleaseAdmin+"/verify", fmt.Sprintf("cert-%d", step), pkg, 200)
		doc := result("POST", clientReleaseAdmin+"/save", fmt.Sprintf("save-%d", step), pkg, 200)["data"].(map[string]any)
		if doc["state"] != "published" || doc["notice"] != "" {
			t.Fatal(doc)
		}
		id := doc["id"].(string)
		again := result("POST", clientReleaseAdmin+"/save", fmt.Sprintf("again-%d", step), pkg, 200)["data"].(map[string]any)
		if again["id"] != id {
			t.Fatal("saving the same link created another release")
		}
		return id
	}
	first, second, third := prepare(1), prepare(2), prepare(3)
	player := &launcherService{manager: s}
	check := func(after, want string, pending int) {
		t.Helper()
		response := httptest.NewRecorder()
		player.ServeHTTP(response, httptest.NewRequest("GET", "https://example.test"+clientReleasePlayer+"?after="+after, nil))
		var doc map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &doc); err != nil || response.Code != 200 || doc["id"] != want ||
			doc["pending_count"] != float64(pending) {
			t.Fatalf("cursor %s got HTTP %d, %v (%v)", after, response.Code, doc, err)
		}
	}
	check(first, second, 2)
	check(second, third, 1)
	check(third, third, 0)
	check("", third, 1)
	result("POST", clientReleaseAdmin+"/action", "pause-chain-third", map[string]any{"id": third, "action": "pause"}, 200)
	fourth := prepare(4)
	check(second, fourth, 1)
	if number(t, s.store.db, "SELECT count(*) FROM gmkit_notices") != beforeNotices {
		t.Fatal("URL-only publication wrote an announcement")
	}
}
