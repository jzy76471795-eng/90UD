package manager

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLauncherSelfUpdatePinWithUnchangedPVF(t *testing.T) {
	s, h, _, _ := directFixture(t)
	s.config.ServerRoot = t.TempDir()
	contents := []byte("isolated PVF")
	if err := os.WriteFile(filepath.Join(s.config.ServerRoot, "Script.pvf"), contents, 0600); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"pvf_version": "same-pvf", "file_sha256": strings.Repeat("1", 64),
		"key_set": strings.Repeat("2", 96), "download_url": "https://example.test/cumulative.zip",
		"client_download_url": "", "source_sha256": fmt.Sprintf("%x", sha256.Sum256(contents)),
		"enabled": true, "confirm": true,
	}
	publish := func(id string, expected int) {
		t.Helper()
		if status, response := call(t, h, http.MethodPost, "/manage/v1/pvf/releases", id, body); status != expected {
			t.Fatalf("publish returned %d, want %d: %v", status, expected, response)
		}
	}
	service := &launcherService{manager: s}
	check := func(expected string) {
		t.Helper()
		data, err := service.pvfLatest(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		item := data["data"].(map[string]any)
		pin, _ := item["launcher_sha256"].(string)
		if pin != expected || item["file_sha256"] != body["file_sha256"] {
			t.Fatalf("latest mismatched binding: %v", item)
		}
	}
	publish("pre-existing", http.StatusOK)
	check("")

	const invalid = "bad launcher SHA"
	body["launcher_sha256"] = invalid
	publish("invalid-combined", http.StatusBadRequest)
	pin := strings.Repeat("a", 64)
	body["launcher_sha256"] = pin
	publish("combined", http.StatusOK)
	publish("combined", http.StatusOK)
	check(pin)
	body["launcher_sha256"] = strings.Repeat("b", 64)
	publish("combined", http.StatusConflict)
	check(pin)
	delete(body, "launcher_sha256")
	body["pvf_version"] = "another-pvf"
	body["file_sha256"] = strings.Repeat("3", 64)
	publish("another", http.StatusOK)
	check("")
}
