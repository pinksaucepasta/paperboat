package systemenv

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"testing"
)

func testEnv(t *testing.T, goos string, files map[string]string, dirs ...string) Env {
	t.Helper()
	root := t.TempDir()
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
	return Env{GOOS: goos, Root: root, Getenv: func(name string) string {
		switch name {
		case "WINDIR", "ProgramFiles", "ProgramData":
			return filepath.Join(root, name)
		}
		return ""
	}, Exists: func(path string) bool { _, err := os.Stat(path); return err == nil }}
}

func rel(t *testing.T, e Env, files []File) []string {
	var out []string
	for _, f := range files {
		r, err := filepath.Rel(e.Root, f.Path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(r))
	}
	return out
}

func TestFilesPerOS(t *testing.T) {
	for _, tc := range []struct {
		name, goos string
		dirs       []string
		want       []string
	}{
		{"container without systemd", "linux", nil, []string{"etc/profile.d/paperboat-env.sh", "etc/bash.bashrc", "etc/environment"}},
		{"debian with systemd", "linux", []string{"etc/bash.bashrc", "etc/zsh", "etc/fish", "run/systemd/system"}, []string{"etc/profile.d/paperboat-env.sh", "etc/bash.bashrc", "etc/zsh/zshenv", "etc/fish/conf.d/paperboat-env.fish", "etc/environment", "etc/systemd/system.conf.d/paperboat-env.conf"}},
		{"fedora", "linux", []string{"etc/bashrc", "usr/bin/zsh", "run/systemd/system"}, []string{"etc/profile.d/paperboat-env.sh", "etc/bashrc", "etc/zshenv", "etc/environment", "etc/systemd/system.conf.d/paperboat-env.conf"}},
		{"macos", "darwin", []string{"opt/homebrew/etc/fish"}, []string{"etc/paperboat/env.sh", "etc/bashrc", "etc/zshenv", "opt/homebrew/etc/fish/conf.d/paperboat-env.fish"}},
		{"windows", "windows", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := testEnv(t, tc.goos, nil, tc.dirs...)
			if got := rel(t, e, e.Files()); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("files %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRenderQuotesEveryValueAsData(t *testing.T) {
	e := testEnv(t, "linux", nil)
	values := map[string]string{"A": "it's $HOME `x`", "B": "line1\nline2", "C": `q"uote\`}
	exports := e.Render(File{Kind: KindShellExports}, values)
	if !strings.Contains(exports, `export A='it'\''s $HOME `+"`x`'\n") || !strings.Contains(exports, "export B='line1\nline2'\n") {
		t.Fatalf("exports %q", exports)
	}
	systemd := e.Render(File{Kind: KindSystemd}, values)
	if !strings.Contains(systemd, `DefaultEnvironment="A=it's $HOME `+"`x`"+`" "B=line1\nline2" "C=q\"uote\\"`) {
		t.Fatalf("systemd %q", systemd)
	}
	block := e.Render(File{Kind: KindEnvironmentBlock}, values)
	if !strings.Contains(block, "A=\"it's $HOME `x`\"\n") || strings.Contains(block, "B=") || strings.Contains(block, "C=") {
		t.Fatalf("pam block %q: values pam_env cannot carry are left out", block)
	}
	if fish := e.Render(File{Kind: KindFishExports}, values); !strings.Contains(fish, `set -gx C 'q"uote\\'`) {
		t.Fatalf("fish %q", fish)
	}
}

func TestSettableRefusesNamesThatBreakTheMachine(t *testing.T) {
	for _, name := range []string{"PATH", "Path", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "HOME", "PAPERBOAT_X", "1BAD"} {
		if Settable(name, "x") {
			t.Fatalf("%s settable", name)
		}
	}
	if !Settable("API_KEY", "x") || Settable("API_KEY", "a\x00b") {
		t.Fatal("API_KEY")
	}
}

type fakeManager struct {
	set   map[string]string
	unset []string
}

func (m *fakeManager) Set(values map[string]string) error {
	m.set = map[string]string{}
	for k, v := range values {
		m.set[k] = v
	}
	return nil
}
func (m *fakeManager) Unset(names []string) error { m.unset = append(m.unset, names...); return nil }

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Install writes every consumer, a value change rewrites them and unsets removed names, and Remove
// leaves every shared file byte-identical and no leftovers.
func TestInstallUpdateRemoveLinux(t *testing.T) {
	const bashrc = "# distro\n[ -z \"$PS1\" ] && return\n"
	const environment = "LANG=C.UTF-8\n"
	e := testEnv(t, "linux", map[string]string{"etc/bash.bashrc": bashrc, "etc/environment": environment, "etc/zsh/zshenv": "export Z=1\n"}, "etc/fish", "run/systemd/system")
	m := &fakeManager{}
	if _, err := e.Install(map[string]string{"API_KEY": "one", "OLD": "x", "PATH": "/evil"}, m); err != nil {
		t.Fatal(err)
	}
	if got := read(t, e.unix("etc/profile.d/paperboat-env.sh")); !strings.Contains(got, "export API_KEY='one'\n") || strings.Contains(got, "PATH") {
		t.Fatalf("profile.d %q", got)
	}
	if got := read(t, e.unix("etc/bash.bashrc")); !strings.HasPrefix(got, "[ -r '"+e.ExportsPath()+"' ] && . ") || !strings.HasSuffix(got, bashrc) {
		t.Fatalf("bash.bashrc %q", got)
	}
	if got := read(t, e.unix("etc/environment")); !strings.HasPrefix(got, environment) || !strings.Contains(got, "API_KEY=\"one\"\n") {
		t.Fatalf("environment %q", got)
	}
	if got := read(t, e.unix("etc/systemd/system.conf.d/paperboat-env.conf")); !strings.Contains(got, `DefaultEnvironment="API_KEY=one" "OLD=x"`) {
		t.Fatalf("systemd %q", got)
	}
	if m.set["API_KEY"] != "one" || m.set["PATH"] != "" {
		t.Fatalf("manager %v", m.set)
	}
	// Windows has no Unix mode bits; there the file only has to exist.
	if info, err := os.Stat(e.RecordPath()); err != nil || goruntime.GOOS != "windows" && info.Mode().Perm() != 0o644 {
		t.Fatalf("record %v %v", info, err)
	}

	// The value changes and OLD is removed from the vault.
	if _, err := e.Install(map[string]string{"API_KEY": "two"}, m); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"etc/profile.d/paperboat-env.sh", "etc/environment", "etc/systemd/system.conf.d/paperboat-env.conf", "etc/fish/conf.d/paperboat-env.fish"} {
		if got := read(t, e.unix(path)); strings.Contains(got, "OLD") || !strings.Contains(got, "two") {
			t.Fatalf("%s after update %q", path, got)
		}
	}
	if strings.Join(m.unset, ",") != "OLD" || strings.Count(read(t, e.unix("etc/bash.bashrc")), Marker) != 1 {
		t.Fatalf("unset %v", m.unset)
	}
	if got := strings.Join(e.Values(), ","); got != "API_KEY=two" {
		t.Fatalf("values %q", got)
	}

	removed, err := e.Remove(m)
	if err != nil || len(removed) == 0 {
		t.Fatalf("remove %v %v", removed, err)
	}
	if read(t, e.unix("etc/bash.bashrc")) != bashrc || read(t, e.unix("etc/environment")) != environment || read(t, e.unix("etc/zsh/zshenv")) != "export Z=1\n" {
		t.Fatal("shared files changed")
	}
	if left := e.Leftovers(); len(left) != 0 {
		t.Fatalf("leftovers %v", left)
	}
	sort.Strings(m.unset)
	if strings.Join(m.unset, ",") != "API_KEY,OLD" || len(e.Values()) != 0 {
		t.Fatalf("unset %v", m.unset)
	}
}

// In a container (no systemd, no system bashrc) `docker exec -it c bash` and cron still get the
// values: profile.d, a created bash.bashrc line and /etc/environment.
func TestInstallContainerLayout(t *testing.T) {
	e := testEnv(t, "linux", nil)
	if _, err := e.Install(map[string]string{"API_KEY": "v"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"etc/profile.d/paperboat-env.sh", "etc/bash.bashrc", "etc/environment"} {
		if _, err := os.Stat(e.unix(path)); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if _, err := os.Stat(e.unix("etc/systemd")); !os.IsNotExist(err) {
		t.Fatalf("systemd drop-in written without systemd: %v", err)
	}
	if _, err := e.Remove(nil); err != nil || len(e.Leftovers()) != 0 {
		t.Fatalf("remove %v %v", err, e.Leftovers())
	}
}

func TestInstallMacAndWindows(t *testing.T) {
	mac := testEnv(t, "darwin", nil)
	m := &fakeManager{}
	if _, err := mac.Install(map[string]string{"API_KEY": "v"}, m); err != nil || m.set["API_KEY"] != "v" {
		t.Fatalf("mac %v %v", m.set, err)
	}
	if got := read(t, mac.unix("etc/zshenv")); !strings.Contains(got, ". '"+mac.unix("etc/paperboat/env.sh")+"'") {
		t.Fatalf("zshenv %q", got)
	}
	if _, err := mac.Remove(m); err != nil || len(mac.Leftovers()) != 0 {
		t.Fatalf("mac leftovers %v %v", mac.Leftovers(), err)
	}
	win := testEnv(t, "windows", nil)
	w := &fakeManager{}
	if _, err := win.Install(map[string]string{"API_KEY": "v"}, w); err != nil || w.set["API_KEY"] != "v" {
		t.Fatalf("windows %v %v", w.set, err)
	}
	if _, err := win.Remove(w); err != nil || len(win.Leftovers()) != 0 || strings.Join(w.unset, ",") != "API_KEY" {
		t.Fatalf("windows remove %v %v", w.unset, err)
	}
}

// A machine whose record cannot be written gets nothing from the service manager: Remove unsets only what
// the record lists, so a value launchd or systemd took without a record would outlive the uninstall.
func TestInstallWithoutRecordLeavesServiceManagerAlone(t *testing.T) {
	e := testEnv(t, "linux", nil)
	if err := os.MkdirAll(filepath.Dir(e.dataDir()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.dataDir(), []byte("a file where the record directory belongs"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &fakeManager{}
	_, err := e.Install(map[string]string{"API_KEY": "v"}, m)
	if err == nil || !strings.Contains(err.Error(), "record the machine ENV") {
		t.Fatalf("install error %v", err)
	}
	if m.set != nil {
		t.Fatalf("service manager got %v without a record", m.set)
	}
}

// P-07: an uninstall leaves no empty ENV directory (/etc/paperboat on Linux and macOS, ~/.config/paperboat for a
// plain user, %ProgramData%\Paperboat on Windows), and keeps one that still holds anything.
func TestPruneDirRemovesOnlyAnEmptyDataDir(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		e := testEnv(t, goos, nil)
		user := e
		user.Home = filepath.Join(e.Root, "home", "alice")
		for _, scope := range []Env{e, user} {
			if _, err := scope.Install(map[string]string{"API_KEY": "v"}, &fakeManager{}); err != nil {
				t.Fatalf("%s install: %v", goos, err)
			}
			if _, err := scope.Remove(&fakeManager{}); err != nil {
				t.Fatalf("%s remove: %v", goos, err)
			}
			if _, err := os.Lstat(scope.dataDir()); !os.IsNotExist(err) {
				t.Fatalf("%s: %s left after remove (%v)", goos, scope.dataDir(), err)
			}
			if err := scope.PruneDir(); err != nil {
				t.Fatalf("%s prune twice: %v", goos, err)
			}
		}
		kept := filepath.Join(user.dataDir(), "config.json")
		if err := os.MkdirAll(user.dataDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(kept, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := user.PruneDir(); err != nil {
			t.Fatalf("%s prune of a used dir: %v", goos, err)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s: prune removed a used directory: %v", goos, err)
		}
		// A data dir that is a link to the user's own storage is kept, whatever the target holds.
		if goruntime.GOOS != "windows" {
			linked := e
			linked.Home = filepath.Join(e.Root, "home", "bob")
			target := filepath.Join(e.Root, "elsewhere")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(linked.dataDir()), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, linked.dataDir()); err != nil {
				t.Fatal(err)
			}
			if err := linked.PruneDir(); err != nil {
				t.Fatalf("%s prune of a linked dir: %v", goos, err)
			}
			if info, err := os.Lstat(linked.dataDir()); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("%s: prune removed a linked data dir: %v", goos, err)
			}
		}
	}
}
