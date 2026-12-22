//go:build !windows

package manager

import "os/exec"

func configureSnapshotProcess(*exec.Cmd) {}
