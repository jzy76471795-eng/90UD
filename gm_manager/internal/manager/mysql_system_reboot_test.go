package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestMySQLSystemRebootChecksStartupAndConnectedPlayers(t *testing.T) {
	online := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/session" {
			t.Errorf("unexpected control route %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		snapshot := gameSession{Complete: true}
		if online {
			snapshot.Connections = []gameConnection{{AccountID: 10}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "session": snapshot})
	}))
	defer server.Close()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	endpointFile := filepath.Join(t.TempDir(), "game-control.json")
	raw, err := json.Marshal(gameEndpoint{Version: 1, Host: "127.0.0.1", Port: port, Token: "isolated-reboot-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(endpointFile, raw, 0600); err != nil {
		t.Fatal(err)
	}

	ready := false
	var calls []string
	service := &Service{
		config: Config{MySQL: &mySQLConnectionConfig{}},
		game:   &gameControl{endpointFile: endpointFile, client: server.Client()},
		checkRebootReady: func(context.Context) error {
			if !ready {
				return fail(409, "reboot_startup_not_ready", "test startup not ready")
			}
			return nil
		},
		systemRunner: func(_ context.Context, command string) error {
			calls = append(calls, command)
			return nil
		},
	}
	checkFailure := func(request lifecycleRequest, code string) {
		t.Helper()
		_, err := service.applyServerAction(context.Background(), request)
		failure, ok := err.(*apiFailure)
		if !ok || failure.Code != code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	checkFailure(lifecycleRequest{Command: "reboot", Force: true}, "reboot_startup_not_ready")
	ready = true
	checkFailure(lifecycleRequest{Command: "reboot"}, "players_online")
	if len(calls) != 0 {
		t.Fatalf("rejected requests called the OS: %v", calls)
	}
	state, err := service.applyServerAction(context.Background(), lifecycleRequest{Command: "reboot", Force: true})
	if err != nil || state.Phase != "reboot_scheduled" {
		t.Fatalf("force reboot did not schedule: %+v %v", state, err)
	}
	ready = false
	state, err = service.applyServerAction(context.Background(), lifecycleRequest{Command: "cancel_reboot"})
	if err != nil || state.Phase != "reboot_cancelled" {
		t.Fatalf("cancel should remain available when startup readiness changes: %+v %v", state, err)
	}
	online, ready = false, true
	state, err = service.applyServerAction(context.Background(), lifecycleRequest{Command: "reboot"})
	if err != nil || state.Phase != "reboot_scheduled" || len(calls) != 3 {
		t.Fatalf("idle reboot did not schedule: %+v %v %v", state, err, calls)
	}
}
