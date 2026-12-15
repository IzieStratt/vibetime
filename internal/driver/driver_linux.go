package driver

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func systemSnapshot() (Snapshot, error) {
	var s Snapshot
	comms, err := filepath.Glob("/proc/[0-9]*/comm")
	if err != nil {
		return s, err
	}
	for _, c := range comms {
		if b, err := os.ReadFile(c); err == nil {
			s.Processes = append(s.Processes, strings.TrimSpace(string(b)))
		}
	}
	if out, err := exec.Command("systemd-inhibit", "--list", "--no-legend", "--no-pager").Output(); err == nil {
		s.Assertions = parseInhibit(string(out))
	}
	return s, nil
}
