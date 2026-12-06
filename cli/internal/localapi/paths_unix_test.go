//go:build darwin || linux

package localapi

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolvePathsUsesCanonicalStateAndSafeRuntimeFallback(t *testing.T) {
	home := localAPITestDir(t)
	environment := map[string]string{}
	if runtime.GOOS == "linux" {
		environment["XDG_STATE_HOME"] = filepath.Join(home, "state")
		environment["XDG_RUNTIME_DIR"] = filepath.Join(home, "missing-runtime")
	} else {
		environment["TMPDIR"] = filepath.Join(home, "missing-runtime")
	}
	paths, err := ResolvePaths(func(key string) string { return environment[key] }, home, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	wantState := filepath.Join(home, "Library", "Application Support", "Paperboat", "state")
	if runtime.GOOS == "linux" {
		wantState = filepath.Join(environment["XDG_STATE_HOME"], "paperboat")
	}
	if paths.StateRoot != wantState || paths.RuntimeRoot != filepath.Join(wantState, "run") || paths.SocketPath != filepath.Join(paths.RuntimeRoot, "local-api.sock") || paths.LockPath != filepath.Join(wantState, "daemon.lock") {
		t.Fatalf("paths=%#v", paths)
	}
	for _, path := range []string{paths.StateRoot, paths.RuntimeRoot} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o700 || fileOwner(info) != os.Geteuid() {
			t.Fatalf("path=%s info=%#v err=%v", path, info, err)
		}
	}
}

func TestResolvePathsUsesSafeRuntimeAndIgnoresRelativeOverrides(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux XDG runtime overrides")
	}
	home := localAPITestDir(t)
	runtimeRoot := filepath.Join(home, "runtime")
	if err := os.Mkdir(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{}
	if runtime.GOOS == "linux" {
		environment["XDG_STATE_HOME"] = filepath.Join(home, "state")
		environment["XDG_RUNTIME_DIR"] = runtimeRoot
	} else {
		environment["TMPDIR"] = runtimeRoot
	}
	paths, err := ResolvePaths(func(key string) string { return environment[key] }, home, os.Geteuid())
	want := filepath.Join(runtimeRoot, "paperboat")
	if os.Geteuid() == 0 { // root never uses a login session's runtime directory (CI runs as root)
		want = filepath.Join(home, "state", "paperboat", "run")
	}
	if err != nil || paths.RuntimeRoot != want {
		t.Fatalf("paths=%#v err=%v", paths, err)
	}
	if runtime.GOOS == "linux" {
		environment["XDG_STATE_HOME"] = "relative"
	} else {
		environment["TMPDIR"] = "relative"
	}
	// A relative XDG value is ignored (XDG spec) and the default is used, never an error.
	paths, err = ResolvePaths(func(key string) string { return environment[key] }, home, os.Geteuid())
	if err != nil || paths.StateRoot != filepath.Join(home, ".local", "state", "paperboat") {
		t.Fatalf("relative override: paths=%#v err=%v", paths, err)
	}
}

func TestDarwinSocketNamespaceIndependentOfTemporaryEnvironment(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin stable per-user socket namespace")
	}
	home := localAPITestDir(t)
	runtimeRoot := filepath.Join(home, "runtime")
	if err := os.Mkdir(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "Library", "Application Support", "Paperboat", "state", "run")
	for _, temporary := range []string{"", runtimeRoot, runtimeRoot + string(os.PathSeparator), filepath.Join(home, "missing"), "relative"} {
		paths, err := ResolvePaths(func(key string) string {
			if key == "TMPDIR" {
				return temporary
			}
			return ""
		}, home, os.Geteuid())
		if err != nil || paths.RuntimeRoot != want || paths.SocketPath != filepath.Join(want, "local-api.sock") {
			t.Fatalf("TMPDIR=%q paths=%#v err=%v", temporary, paths, err)
		}
	}
}

func TestResolvePathsRejectsPermissiveOwnedRuntimeDirectory(t *testing.T) {
	home := localAPITestDir(t)
	runtimeRoot := filepath.Join(home, "runtime")
	if err := os.Mkdir(runtimeRoot, 0o733); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtimeRoot, 0o733); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{}
	if runtime.GOOS == "linux" {
		environment["XDG_STATE_HOME"] = filepath.Join(home, "state")
		environment["XDG_RUNTIME_DIR"] = runtimeRoot
	} else {
		environment["TMPDIR"] = runtimeRoot
	}
	paths, err := ResolvePaths(func(key string) string { return environment[key] }, home, os.Geteuid())
	if err != nil || paths.RuntimeRoot == filepath.Join(runtimeRoot, "paperboat") {
		t.Fatalf("paths=%#v err=%v", paths, err)
	}
}

func TestRootSocketIgnoresTheLoginSessionRuntimeDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux runtime directory")
	}
	// "/" is root-owned and not group/world writable, so it would otherwise pass as root's runtime directory.
	base, err := linuxRuntimeBase(func(key string) string { return map[string]string{"XDG_RUNTIME_DIR": "/"}[key] }, 0)
	if err != nil || base != "" {
		t.Fatalf("root runtime base = %q, %v", base, err)
	}
	if base, err := linuxRuntimeBase(func(string) string { return "relative" }, 1000); err != nil || base == "relative" {
		t.Fatalf("relative XDG_RUNTIME_DIR = %q, %v; want the default", base, err)
	}
}

// The user's own directory permissions never block Paperboat: a loose state parent (group-writable home, 0777
// ~/.local) is accepted and only Paperboat's own directories are kept 0700.
func TestResolvePathsAcceptsLooseUserParents(t *testing.T) {
	home := localAPITestDir(t)
	loose := filepath.Join(home, "loose")
	if err := os.Mkdir(loose, 0o777); err != nil || os.Chmod(loose, 0o777) != nil {
		t.Fatal(err)
	}
	environment := map[string]string{"XDG_STATE_HOME": loose}
	paths, err := ResolvePaths(func(key string) string { return environment[key] }, filepath.Join(loose, "home"), os.Geteuid())
	if err != nil {
		t.Fatalf("loose parent refused: %v", err)
	}
	if info, err := os.Stat(paths.StateRoot); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state root %s: %v %v", paths.StateRoot, info, err)
	}
	if info, _ := os.Stat(loose); info.Mode().Perm() != 0o777 {
		t.Fatal("the user's directory was changed")
	}
	// Paperboat's own directory loosened afterwards is put back to 0700, not refused.
	if err := os.Chmod(paths.StateRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePaths(func(key string) string { return environment[key] }, filepath.Join(loose, "home"), os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(paths.StateRoot); info.Mode().Perm() != 0o700 {
		t.Fatalf("own directory mode %v", info.Mode().Perm())
	}
}
