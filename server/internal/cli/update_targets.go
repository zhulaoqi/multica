package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// CollectUpdateTargets returns the unique multica binaries an upgrade must
// replace: the executable running this command, the daemon's executable, and
// every multica found on PATH. Symlinks collapse to the real file.
func CollectUpdateTargets(currentPath, daemonPath, pathEnv string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(path string) error {
		path = strings.TrimSpace(path)
		if path == "" {
			return nil
		}
		resolved, err := resolveUpdateTarget(path)
		if err != nil {
			return err
		}
		if seen[resolved] {
			return nil
		}
		seen[resolved] = true
		out = append(out, resolved)
		return nil
	}
	if err := add(currentPath); err != nil {
		return nil, err
	}
	if err := add(daemonPath); err != nil {
		return nil, err
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, updateBinaryName())
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if err := add(candidate); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no multica binary found to update")
	}
	return out, nil
}

func resolveUpdateTarget(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", resolved)
	}
	return resolved, nil
}

func updateBinaryName() string {
	if runtime.GOOS == "windows" {
		return "multica.exe"
	}
	return "multica"
}

// VerifyBinaryVersion runs `<path> --version` and checks that the reported
// version matches want.
func VerifyBinaryVersion(path, want string) error {
	cmd := exec.Command(path, "--version")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("run %s --version: %w", path, err)
	}
	got := parseCLIVersion(string(out))
	if got != want {
		return fmt.Errorf("%s reports version %s, want %s", path, got, want)
	}
	return nil
}

func parseCLIVersion(raw string) string {
	line, _, _ := strings.Cut(raw, "\n")
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) >= 2 && (fields[0] == "multica" || fields[0] == "multica.exe") {
		return fields[1]
	}
	return strings.TrimSpace(line)
}

// InstallBinary writes binaryData over path, creating the parent directory
// when needed. The daemon must already be stopped if path is the running
// daemon binary.
func InstallBinary(path string, binaryData []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.WriteFile(path, binaryData, 0o755); err != nil {
			return err
		}
		return nil
	}
	return writeBinary(path, binaryData)
}
