package manager

import (
	"context"
	"database/sql"
	"encoding/json"
)

const launcherUpdateSection = "gm_manager.launcher_update"

type launcherUpdateBinding struct {
	Version     string `json:"version"`
	PVF         string `json:"pvf_sha256"`
	LauncherSHA string `json:"launcher_sha256"`
}

func persistPVFLauncher(ctx context.Context, tx *sql.Tx, release pvfRelease, mysql bool) error {
	if release.LauncherSHA == "" {
		return nil
	}
	return setGameConfigForBackend(ctx, tx, launcherUpdateSection, launcherUpdateBinding{
		Version: release.Version, PVF: release.SHA, LauncherSHA: release.LauncherSHA,
	}, mysql)
}

func (v *launcherPVF) currentLauncherSHA() string {
	if !v.enabled || v.url == "" || v.launcherBinding == "" {
		return ""
	}
	var binding launcherUpdateBinding
	if json.Unmarshal([]byte(v.launcherBinding), &binding) != nil ||
		binding.Version != v.version || binding.PVF != v.digest || !launcherHex(binding.LauncherSHA, 64) {
		return ""
	}
	return binding.LauncherSHA
}
