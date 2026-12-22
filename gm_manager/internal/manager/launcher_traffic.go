package manager

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"newadmin/internal/adminapi"
)

type launcherTrafficRow struct {
	Requests    uint64 `json:"requests"`
	BodyBytes   uint64 `json:"body_bytes"`
	NotModified uint64 `json:"not_modified"`
}

type launcherTraffic struct {
	mu      sync.Mutex
	started time.Time
	rows    map[string]launcherTrafficRow
}

// Record fixed route names. Dynamic resource identifiers are grouped by prefix.
func launcherTrafficRoute(path string) string {
	switch path {
	case "/launcher/v1/meta", "/launcher/v1/notices", "/launcher/v1/announcements", launcherAnnouncementStream,
		"/launcher/v1/announcements/receipt", "/launcher/v1/client-release",
		"/launcher/v1/client-repair", "/launcher/v1/pvf/latest", "/launcher/v1/pvf/key",
		"/launcher/v1/sessions", "/launcher/v1/sessions/current",
		"/launcher/v1/party-relay/grants", "/launcher/v1/registration",
		"/launcher/v1/multi-open", "/launcher/v1/recharge", "/recharge",
		"/launcher/v1/assist", "/launcher/v1/adventure/collection", "/launcher/v1/adventure/operation":
		return path
	}
	switch {
	case strings.HasPrefix(path, launcherResourcePrefix):
		return launcherResourcePrefix + "*"
	case strings.HasPrefix(path, "/launcher/v1/patches/"):
		return "/launcher/v1/patches/*"
	default:
		return "other"
	}
}

type launcherTrafficWriter struct {
	http.ResponseWriter
	bodyBytes uint64
	status    int
}

func (w *launcherTrafficWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *launcherTrafficWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bodyBytes += uint64(n)
	return n, err
}

func (w *launcherTrafficWriter) ReadFrom(r io.Reader) (int64, error) {
	if reader, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err := reader.ReadFrom(r)
		w.bodyBytes += uint64(n)
		return n, err
	}
	return io.Copy(struct{ io.Writer }{w}, r)
}

func (w *launcherTrafficWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (m *launcherTraffic) observe(next http.Handler) http.Handler {
	m.mu.Lock()
	if m.rows == nil {
		m.started = time.Now()
		m.rows = make(map[string]launcherTrafficRow)
	}
	m.mu.Unlock()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counter := &launcherTrafficWriter{ResponseWriter: w}
		defer func() {
			key := launcherTrafficRoute(r.URL.Path)
			m.mu.Lock()
			defer m.mu.Unlock()
			row := m.rows[key]
			row.Requests++
			row.BodyBytes += counter.bodyBytes
			if counter.status == http.StatusNotModified {
				row.NotModified++
			}
			m.rows[key] = row
		}()
		next.ServeHTTP(counter, r)
	})
}

func (s *Service) launcherTrafficStatus(w http.ResponseWriter, _ *http.Request) {
	m := &s.launcherTraffic
	m.mu.Lock()
	rows := make(map[string]launcherTrafficRow, len(m.rows))
	started := m.started
	for route, row := range m.rows {
		rows[route] = row
	}
	m.mu.Unlock()
	write(w, http.StatusOK, adminapi.Envelope{OK: true, Data: map[string]any{"started_at": started, "routes": rows}})
}
