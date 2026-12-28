//go:build windows

package cli

import (
	"fmt"
	"os/exec"
	"strings"
)

// ProcessExecutable returns the executable path of pid.
func ProcessExecutable(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	out, err := exec.Command("wmic", "process", "where", fmt.Sprintf("ProcessId=%d", pid), "get", "ExecutablePath", "/value").Output()
	if err != nil {
		return "", fmt.Errorf("read daemon executable: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(line), "executablepath=") {
			path := strings.TrimSpace(line[len("ExecutablePath="):])
			if path != "" {
				return path, nil
			}
		}
	}
	return "", fmt.Errorf("daemon pid %d has no executable path", pid)
}
