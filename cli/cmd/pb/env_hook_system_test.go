package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

func systemHookTestEnv(t *testing.T, goos string, files map[string]string, dirs ...string) systemenv.Env {
	t.Helper()
	root, err := os.MkdirTemp("", "pbsys") // short: the socket path must fit sun_path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return systemenv.Env{GOOS: goos, Root: root, Getenv: func(name string) string {
		switch name {
		case "WINDIR", "ProgramFiles", "ProgramData":
			return filepath.Join(root, name)
		}
		return ""
	}, Exists: func(path string) bool { _, err := os.Stat(path); return err == nil }}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Every system startup file gets the hook line once, guarded by the pb path test; uninstall takes
// exactly those lines out again, removes the files only the hook owns and leaves nothing behind.
func TestSystemEnvHookInstallAndRemoveLinux(t *testing.T) {
	const bashrc = "# distro bashrc\n[ -z \"$PS1\" ] && return\nPS1='$ '\n"
	const zshenv = "export ZDOTDIR_SET=1\n"
	env := systemHookTestEnv(t, "linux", map[string]string{"etc/bash.bashrc": bashrc, "etc/zsh/zshenv": zshenv}, "etc/fish")
	pb := "/usr/local/bin/pb"
	for i := 0; i < 2; i++ { // installing again changes nothing
		written, err := installSystemEnvironmentHook(env, pb)
		if err != nil {
			t.Fatal(err)
		}
		if len(written) != 4 {
			t.Fatalf("written %v", written)
		}
	}
	profile := readTestFile(t, filepath.Join(env.Root, "etc/profile.d/paperboat-env.sh"))
	if !strings.Contains(profile, "[ -x '/usr/local/bin/pb' ] && eval") || !strings.HasSuffix(profile, envHookMarker+"\n") {
		t.Fatalf("profile.d file %q", profile)
	}
	bash := readTestFile(t, filepath.Join(env.Root, "etc/bash.bashrc"))
	if !strings.HasPrefix(bash, "[ -x '/usr/local/bin/pb' ]") || !strings.HasSuffix(bash, bashrc) || strings.Count(bash, envHookMarker) != 1 {
		t.Fatalf("bash.bashrc %q: the hook goes first, once, before the early return", bash)
	}
	if z := readTestFile(t, filepath.Join(env.Root, "etc/zsh/zshenv")); !strings.HasPrefix(z, zshenv) || !strings.Contains(z, "--emit zsh") {
		t.Fatalf("zshenv %q", z)
	}
	if f := readTestFile(t, filepath.Join(env.Root, "etc/fish/conf.d/paperboat-env.fish")); !strings.Contains(f, "test -x '/usr/local/bin/pb'; and") {
		t.Fatalf("fish %q", f)
	}
	info, err := os.Stat(env.RecordPath())
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("machine record %v %v: every user must read it", info, err)
	}
	if left := systemEnvHookLeftovers(env); len(left) != 5 {
		t.Fatalf("installed state %v", left)
	}

	removed, err := removeSystemEnvironmentHook(env)
	if err != nil || len(removed) != 4 {
		t.Fatalf("removed %v %v", removed, err)
	}
	if got := readTestFile(t, filepath.Join(env.Root, "etc/bash.bashrc")); got != bashrc {
		t.Fatalf("bash.bashrc after uninstall %q", got)
	}
	if got := readTestFile(t, filepath.Join(env.Root, "etc/zsh/zshenv")); got != zshenv {
		t.Fatalf("zshenv after uninstall %q", got)
	}
	for _, owned := range []string{"etc/profile.d/paperboat-env.sh", "etc/fish/conf.d/paperboat-env.fish"} {
		if _, err := os.Stat(filepath.Join(env.Root, owned)); !os.IsNotExist(err) {
			t.Fatalf("%s left: %v", owned, err)
		}
	}
	if left := systemEnvHookLeftovers(env); len(left) != 0 {
		t.Fatalf("uninstall leftovers %v", left)
	}
	if removed, err := removeSystemEnvironmentHook(env); err != nil || len(removed) != 0 {
		t.Fatalf("second uninstall %v %v", removed, err)
	}
}

func TestSystemEnvHookWindowsProfiles(t *testing.T) {
	env := systemHookTestEnv(t, "windows", nil, "ProgramFiles/PowerShell/7")
	written, err := installSystemEnvironmentHook(env, `C:\Program Files\Paperboat\pb.exe`)
	if err != nil || len(written) != 2 {
		t.Fatalf("written %v %v", written, err)
	}
	for _, path := range written {
		if body := readTestFile(t, path); !strings.Contains(body, "Test-Path -LiteralPath 'C:\\Program Files\\Paperboat\\pb.exe'") {
			t.Fatalf("%s: %q", path, body)
		}
	}
	if _, err := removeSystemEnvironmentHook(env); err != nil {
		t.Fatal(err)
	}
	if left := systemEnvHookLeftovers(env); len(left) != 0 {
		t.Fatalf("leftovers %v", left)
	}
}

// A user without a hook of their own gets the values from the daemon's socket, and nothing at all
// (quietly) when the machine-wide hook is not installed.
func TestSystemEnvHookLoadsFromDaemonSocket(t *testing.T) {
	env := systemHookTestEnv(t, "linux", nil)
	if r := loadSystemEnvironmentHook(context.Background(), env); !r.quiet {
		t.Fatalf("no record: %+v", r)
	}
	if _, err := installSystemEnvironmentHook(env, "/usr/local/bin/pb"); err != nil {
		t.Fatal(err)
	}
	if r := loadSystemEnvironmentHook(context.Background(), env); r.reason == "" {
		t.Fatalf("daemon down: %+v", r)
	}
	if err := os.MkdirAll(filepath.Dir(env.SocketPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", env.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string][]string{"values": {"API_KEY=a'b", "bad name=x", "NUL=a\x00b"}})
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	r := loadSystemEnvironmentHook(context.Background(), env)
	if r.reason != "" || r.quiet || len(r.values) != 1 || r.values[0] != "API_KEY=a'b" {
		t.Fatalf("result %+v", r)
	}
}

// A user with their own hook who cannot read the recipe key keeps their own values and gets the
// recipe's from the daemon socket; with the socket down they still keep their own values.
func TestRecipeValuesFallBackToSocketWhenKeyUnreadable(t *testing.T) {
	env := systemHookTestEnv(t, "linux", nil)
	oldEnv, oldVault := envHookSystemEnv, recipeVaultEnvironment
	t.Cleanup(func() { envHookSystemEnv, recipeVaultEnvironment = oldEnv, oldVault })
	envHookSystemEnv = func() systemenv.Env { return env }
	recipeVaultEnvironment = func(context.Context, *cobra.Command) ([]string, error) {
		return nil, &fs.PathError{Op: "open", Path: "/root/.config/paperboat/recipe-key.json", Err: fs.ErrPermission}
	}
	own := []string{"OWN=1", "API_KEY=mine"}
	if got, err := withRecipeVaultValues(context.Background(), nil, own); err != nil || strings.Join(got, ",") != "OWN=1,API_KEY=mine" {
		t.Fatalf("no system hook: %v %v", got, err)
	}
	if _, err := installSystemEnvironmentHook(env, "/usr/local/bin/pb"); err != nil {
		t.Fatal(err)
	}
	if got, err := withRecipeVaultValues(context.Background(), nil, own); err != nil || len(got) != 2 {
		t.Fatalf("socket down: %v %v", got, err)
	}
	if err := os.MkdirAll(filepath.Dir(env.SocketPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", env.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string][]string{"values": {"API_KEY=recipe", "DB_URL=x"}})
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	got, err := withRecipeVaultValues(context.Background(), nil, own)
	if err != nil || strings.Join(got, ",") != "OWN=1,API_KEY=mine,DB_URL=x" {
		t.Fatalf("with socket: %v %v (own values win, recipe adds the rest)", got, err)
	}
}
