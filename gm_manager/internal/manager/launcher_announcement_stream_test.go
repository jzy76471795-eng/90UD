package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLauncherAnnouncementStreamWakesOnCommitAndReplays(t *testing.T) {
	s, admin := newTestService(t)
	s.config.DirectDatabase = true
	l := newLauncherService(s, nil, "127.0.0.1")
	const account = 101
	_, err := s.store.db.Exec(`
		CREATE TABLE gmkit_config(section TEXT PRIMARY KEY,value TEXT NOT NULL);
		INSERT INTO gmkit_config VALUES('maintenancePolicy','{"enabled":false}');
		CREATE TABLE gmkit_ban_rules(kind TEXT,value TEXT,revoked_at TEXT,expires_at TEXT);
		CREATE TABLE gmkit_bans(account_id INTEGER,expires_at TEXT);
		CREATE TABLE gmkit_audit(action TEXT,summary TEXT,actor TEXT,request_id TEXT,outcome TEXT,created_at TEXT);
		CREATE TABLE gmkit_announcements(id INTEGER PRIMARY KEY AUTOINCREMENT,content TEXT,color TEXT,source TEXT,created_at TEXT,expires_at TEXT);
		CREATE TABLE manager_job_rules(section TEXT PRIMARY KEY,revision INTEGER);
		CREATE TABLE manager_job_receipts(section TEXT,target_id INTEGER,period TEXT,result_json TEXT,created_at TEXT);
		INSERT INTO manager_job_rules VALUES('announcement.navigation',1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	var resolves atomic.Int32
	var revoked atomic.Bool
	attachGame(t, l.manager, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/launcher/resolve" || r.Header.Get("Authorization") != "Bearer fixture-game-token" {
			http.Error(w, "unexpected game request", http.StatusBadRequest)
			return
		}
		resolves.Add(1)
		if revoked.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]string{"code": "AUTH_FAILED"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": launcherIdentity{
			AccountID: account, SessionID: "stream-fixture", RemoteIP: "127.0.0.1", ExpiresAt: time.Now().Add(time.Minute).Format(time.RFC3339Nano),
		}})
	})
	publish := func(key, text string) {
		t.Helper()
		if status, response := call(t, admin, "POST", "/manage/v1/announcements", key, map[string]any{
			"section": "announcement.navigation", "content": text, "confirm": true,
		}); status != http.StatusOK {
			t.Fatalf("publish failed %d: %v", status, response)
		}
	}
	player := httptest.NewUnstartedServer(l.manager.launcherTraffic.observe(l))
	player.Config.WriteTimeout = 500 * time.Millisecond
	player.StartTLS()
	defer player.Close()
	open := func(server *httptest.Server, path string) *http.Response {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer stream-fixture")
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { response.Body.Close() })
		return response
	}
	read := func(stream *bufio.Reader) launcherAnnouncementUpdate {
		t.Helper()
		for {
			line, err := stream.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if value, ok := strings.CutPrefix(line, "data: "); ok {
				var update launcherAnnouncementUpdate
				if err := json.Unmarshal([]byte(value), &update); err != nil {
					t.Fatal(err)
				}
				return update
			}
		}
	}
	publish("stream-before", "existing baseline announcement")
	response := open(player, launcherAnnouncementStream)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("stream returned HTTP %d, %s", response.StatusCode, response.Header.Get("Content-Type"))
	}
	stream := bufio.NewReader(response.Body)
	baseline := read(stream)
	if baseline.Cursor < 1 || baseline.Announcement != nil {
		t.Fatalf("unexpected baseline: %+v", baseline)
	}
	// Sleep beyond the ordinary server's write deadline. Idle streams do not
	// poll authentication or replay rows before the next committed publication.
	time.Sleep(600 * time.Millisecond)
	if resolves.Load() != 1 {
		t.Fatalf("idle stream made %d game identity requests", resolves.Load())
	}
	publish("stream-live", "fresh scroll\nfrom GM")
	live := read(stream)
	if live.Cursor <= baseline.Cursor || live.Announcement == nil || live.Announcement.Content != "fresh scroll\nfrom GM" {
		t.Fatalf("missing committed announcement: %+v", live)
	}
	response.Body.Close()
	publish("stream-replay", "second after disconnect")
	replayResponse := open(player, launcherAnnouncementStream+"?since="+strconv.FormatInt(live.Cursor, 10))
	defer replayResponse.Body.Close()
	replayStream := bufio.NewReader(replayResponse.Body)
	replay := read(replayStream)
	if replay.Announcement == nil || replay.Announcement.Content != "second after disconnect" || replay.Cursor <= live.Cursor {
		t.Fatalf("reconnect did not replay precisely after cursor: %+v", replay)
	}
	oldResponse := open(player, "/launcher/v1/announcements?since="+strconv.FormatInt(live.Cursor, 10))
	defer oldResponse.Body.Close()
	var old launcherAnnouncementUpdate
	if err := json.NewDecoder(oldResponse.Body).Decode(&old); err != nil || old.Cursor != replay.Cursor || old.Announcement == nil {
		t.Fatalf("legacy lookup did not see the same announcement: %+v: %v", old, err)
	}
	rule := jobRule{section: "announcement.navigation", revision: 1, value: map[string]any{
		"enabled": true, "content": "scheduled scroll", "interval": float64(60),
	}}
	if err := s.runRule(context.Background(), rule, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	scheduled := read(replayStream)
	if scheduled.Announcement == nil || scheduled.Announcement.Content != "scheduled scroll" || scheduled.Cursor <= replay.Cursor {
		t.Fatalf("scheduled transaction did not wake stream: %+v", scheduled)
	}
	revoked.Store(true)
	publish("stream-revoked", "must not pass a revoked stream")
	tail, err := io.ReadAll(replayStream)
	if err != nil || strings.Contains(string(tail), "data:") {
		t.Fatalf("revoked stream received more data or did not close: %q: %v", tail, err)
	}
	if status := open(player, launcherAnnouncementStream).StatusCode; status != http.StatusUnauthorized {
		t.Fatalf("revoked reconnect returned HTTP %d", status)
	}
	// Use accelerated heartbeats and close the test database after opening the
	// stream. Idle heartbeats must continue without database or identity calls.
	revoked.Store(false)
	heartbeatPlayer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := l.serveAnnouncementStream(w, r, "127.0.0.1", 20*time.Millisecond); err != nil {
			t.Error(err)
			http.Error(w, "cannot start heartbeat fixture", http.StatusInternalServerError)
		}
	}))
	defer heartbeatPlayer.Close()
	heartbeatResponse := open(heartbeatPlayer, launcherAnnouncementStream)
	defer heartbeatResponse.Body.Close()
	heartbeatStream := bufio.NewReader(heartbeatResponse.Body)
	_ = read(heartbeatStream)
	identityCalls := resolves.Load()
	if err := s.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	for received := 0; received < 3; {
		line, err := heartbeatStream.ReadString('\n')
		if err != nil {
			t.Fatalf("heartbeat queried the closed database: %v", err)
		}
		if line == ": keepalive\n" {
			received++
		}
	}
	if resolves.Load() != identityCalls {
		t.Fatal("heartbeats resolved the game identity")
	}
}
