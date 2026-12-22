package manager

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const launcherResourcePrefix = "/launcher/v1/resources/"

// Serve only the active PVF and its release archives. The PVF digest names
// each file so changing the active release cannot serve stale bundle bytes.
func (l *launcherService) serveResourceUpdate(w http.ResponseWriter, r *http.Request) {
	failDownload := func(status int, code, message string) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
	}
	requestName := strings.TrimPrefix(r.URL.Path, launcherResourcePrefix)
	extension, contentType, downloadName := ".zip", "application/zip", "90US-update.zip"
	requestedDigest := ""
	switch requestName {
	case "current.zip":
	case "manual.zip":
		extension, downloadName = ".manual.zip", "90US-client.zip"
	case "incremental.zip":
		extension, downloadName = ".incremental.zip", "90US-client-incremental.zip"
	case "Script.pvf":
		extension, contentType, downloadName = ".pvf", "application/octet-stream", "Script.pvf"
	default:
		digest, zipped := strings.CutSuffix(requestName, ".zip")
		if !zipped || !launcherHex(digest, 64) {
			failDownload(404, "NOT_FOUND", "resource update not found")
			return
		}
		requestedDigest = digest
	}
	current, err := l.currentPVF(r.Context())
	if err != nil {
		failDownload(503, "PVF_REGISTRY_UNAVAILABLE", "PVF registry unavailable")
		return
	}
	if current == nil || !current.enabled || !launcherHex(current.digest, 64) ||
		(requestedDigest != "" && current.digest != requestedDigest) {
		failDownload(404, "NOT_FOUND", "resource update is not active")
		return
	}
	name := current.digest + extension
	select {
	case l.downloads <- struct{}{}:
		defer func() { <-l.downloads }()
	default:
		failDownload(503, "DOWNLOAD_BUSY", "resource update download limit reached")
		return
	}
	root := filepath.Join(l.manager.config.ServerRoot, "server_proto", "resources", "launcher")
	if l.manager.config.MySQLRehearsal != nil {
		root = filepath.Join(l.manager.config.DataDirectory, "launcher-resources")
	}
	file, err := os.Open(filepath.Join(root, name))
	if err != nil {
		failDownload(404, "NOT_FOUND", "resource update file unavailable")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 4 {
		failDownload(404, "NOT_FOUND", "resource update file invalid")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Disposition", "attachment; filename="+downloadName)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	http.ServeContent(w, r, name, info.ModTime(), file)
}
