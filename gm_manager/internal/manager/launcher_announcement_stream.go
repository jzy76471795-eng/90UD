package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const launcherAnnouncementStream = "/launcher/v1/announcements/live"
const announcementHeartbeat = 25 * time.Second

// Closing the current generation wakes every connected request without
// attaching a queue to each connection. The database remains the replay log.
type announcementWake struct {
	mu      sync.Mutex
	changed chan struct{}
}

func (a *announcementWake) current() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.changed == nil {
		a.changed = make(chan struct{})
	}
	return a.changed
}

func (a *announcementWake) notify() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.changed != nil {
		close(a.changed)
		a.changed = nil
	}
}

func (l *launcherService) serveAnnouncementStream(w http.ResponseWriter, r *http.Request, ip string, heartbeatInterval time.Duration) error {
	if r.Method != http.MethodGet {
		return fail(405, "INVALID_REQUEST", "method not allowed")
	}
	since, err := announcementCursor(r)
	if err != nil {
		return err
	}
	select {
	case l.announcementStreams <- struct{}{}:
		defer func() { <-l.announcementStreams }()
	default:
		return fail(503, "ANNOUNCEMENT_STREAM_BUSY", "announcement stream capacity reached")
	}
	ctx := r.Context()
	auth := func(ctx context.Context) (launcherIdentity, error) {
		request, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		return l.identity(request, r, ip)
	}
	id, err := auth(ctx)
	if err != nil {
		return err
	}
	expires, err := time.Parse(time.RFC3339Nano, id.ExpiresAt)
	if err != nil || !expires.After(time.Now()) {
		return fail(401, "AUTH_FAILED", "game login expired")
	}
	ctx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	read := func(cursor int64) (launcherAnnouncementUpdate, error) {
		query, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		return l.announcementsAfter(query, cursor)
	}
	// Subscribe before reading the cursor. A concurrent commit either appears in
	// that read or closes this generation and causes another read.
	wake := l.manager.announcementWake.current()
	update, err := read(since)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	send := func(frame string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The ordinary listener applies a fixed 30 second write timeout.
		// Give each frame its own bounded deadline, with none while idle.
		if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := io.WriteString(w, frame); err != nil {
			return err
		}
		if err := controller.Flush(); err != nil {
			return err
		}
		err := controller.SetWriteDeadline(time.Time{})
		if errors.Is(err, http.ErrNotSupported) {
			return nil
		}
		return err
	}
	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	first := true
	for {
		if first || update.Cursor > since {
			data, err := json.Marshal(update)
			if err != nil || send(fmt.Sprintf("id: %d\ndata: %s\n\n", update.Cursor, data)) != nil {
				return nil
			}
			first = false
			since = update.Cursor
		}
		if update.Announcement != nil {
			update, err = read(since)
			if err != nil {
				return nil
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-l.manager.shutdown:
			return nil
		case <-heartbeat.C:
			if send(": keepalive\n\n") != nil {
				return nil
			}
		case <-wake:
			wake = l.manager.announcementWake.current()
			// Account bans and external token revocations are rechecked before
			// fetching new content. Heartbeats carry no authenticated data.
			current, authErr := auth(ctx)
			if authErr != nil || current.AccountID != id.AccountID || current.SessionID != id.SessionID {
				return nil
			}
			update, err = read(since)
			if err != nil {
				return nil
			}
		}
	}
}
