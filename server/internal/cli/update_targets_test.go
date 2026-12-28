package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCollectUpdateTargetsIncludesCurrentDaemonAndPathCopies(t *testing.T) {
	root := t.TempDir()
	current := writeFakeMultica(t, filepath.Join(root, "current", binaryName()))
	daemon := writeFakeMultica(t, filepath.Join(root, "daemon", binaryName()))
	pathCopy := writeFakeMultica(t, filepath.Join(root, "path", binaryName()))
	other := writeFakeMultica(t, filepath.Join(root, "other", binaryName()))

	got, err := CollectUpdateTargets(current, daemon, filepath.Dir(pathCopy)+string(os.PathListSeparator)+filepath.Dir(other))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		mustEval(t, current):  true,
		mustEval(t, daemon):   true,
		mustEval(t, pathCopy): true,
		mustEval(t, other):    true,
	}
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %d paths", got, len(want))
	}
	for _, path := range got {
		if !want[path] {
			t.Fatalf("unexpected target %s in %v", path, got)
		}
	}
}

func TestCollectUpdateTargetsDedupsSymlinkAndRealPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink layout differs on windows")
	}
	root := t.TempDir()
	real := writeFakeMultica(t, filepath.Join(root, "real", binaryName()))
	linkDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, binaryName())
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	got, err := CollectUpdateTargets(link, real, linkDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != mustEval(t, real) {
		t.Fatalf("targets = %v, want [%s]", got, mustEval(t, real))
	}
}

func TestProcessExecutableFindsCurrentProcess(t *testing.T) {
	got, err := ProcessExecutable(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(got) == "" {
		t.Fatal("empty executable path")
	}
}

func TestVerifyBinaryVersionRejectsMismatch(t *testing.T) {
	root := t.TempDir()
	bin := writeFakeMulticaVersion(t, filepath.Join(root, binaryName()), "old-version")
	if err := VerifyBinaryVersion(bin, "new-version"); err == nil {
		t.Fatal("expected version mismatch")
	}
	if err := VerifyBinaryVersion(bin, "old-version"); err != nil {
		t.Fatal(err)
	}
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "multica.exe"
	}
	return "multica"
}

func writeFakeMultica(t *testing.T, path string) string {
	t.Helper()
	return writeFakeMulticaVersion(t, path, "test")
}

func writeFakeMulticaVersion(t *testing.T, path, version string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho 'multica " + version + " (commit: test, built: test)'\n"
	if runtime.GOOS == "windows" {
		script = "@echo multica " + version + " (commit: test, built: test)\r\n"
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustEval(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
