package manager

import (
	"encoding/json"
	"net/http"
	"newadmin/internal/adminapi"
	"time"
)

func (s *Service) jobsStatus(w http.ResponseWriter, r *http.Request) {
	section := r.URL.Query().Get("section")
	rows, err := s.store.db.QueryContext(r.Context(), `SELECT r.section,r.value_json,r.revision,
		(SELECT COUNT(*) FROM manager_job_receipts p WHERE p.section=r.section),
		COALESCE((SELECT MAX(p.created_at) FROM manager_job_receipts p WHERE p.section=r.section),''),
		COALESCE(f.message,'')
		FROM manager_job_rules r LEFT JOIN manager_job_failures f ON f.section=r.section
		WHERE (?='' OR r.section=?) ORDER BY r.section`, section, section)
	if err != nil {
		writeError(w, err, "")
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var name, raw, last, message string
		var revision int64
		var count int
		if err = rows.Scan(&name, &raw, &revision, &count, &last, &message); err != nil {
			writeError(w, err, "")
			return
		}
		value := map[string]any{}
		_ = json.Unmarshal([]byte(raw), &value)
		enabled := value["enabled"] == true
		if name == "registration" {
			enabled = value["reward_enabled"] == true
		}
		items = append(items, map[string]any{"section": name, "revision": revision, "enabled": enabled, "delivered": count, "last_delivery": last, "last_error": message})
	}
	if err = rows.Err(); err != nil {
		writeError(w, err, "")
		return
	}
	write(w, 200, adminapi.Envelope{OK: true, Data: map[string]any{"worker_enabled": s.config.EnableJobs, "items": items, "checked_at": time.Now().UTC()}})
}
