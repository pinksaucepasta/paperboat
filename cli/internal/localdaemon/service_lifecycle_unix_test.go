//go:build linux || darwin

package localdaemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"howett.net/plist"
)

type stoppedLaunchdRunner struct {
	registered bool
	calls      []string
}

func (r *stoppedLaunchdRunner) Run(_ context.Context, tool string, args ...string) error {
	r.calls = append(r.calls, tool+" "+strings.Join(args, " "))
	switch args[0] {
	case "bootstrap":
		r.registered = true
	case "bootout":
		r.registered = false
	case "print", "kickstart":
		if !r.registered {
			return errors.New("launchctl: service not found")
		}
	}
	return nil
}
func (r *stoppedLaunchdRunner) Output(ctx context.Context, tool string, args ...string) (string, error) {
	err := r.Run(ctx, tool, args...)
	if err != nil {
		return "", err
	}
	return "job = {\nstate = running\npid = 123\n}", nil
}

func TestDarwinInstalledDeclarationRejectsUnsafeFiles(t *testing.T) {
	config := serviceConfig{Platform: "darwin", Root: shorttemp.Dir(t), Home: shorttemp.Dir(t), Executable: serviceExecutable(t), Username: "test", Group: "staff", UID: os.Geteuid(), Runner: &stoppedLaunchdRunner{}}
	path := filepath.Join(config.Root, "Library", "LaunchDaemons", hostservice.DaemonLabel+".plist")
	body, err := plist.Marshal(struct {
		Label     string   `plist:"Label"`
		Arguments []string `plist:"ProgramArguments"`
	}{hostservice.DaemonLabel, []string{config.Executable, "daemon"}}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = darwinServiceInstalled(path, config.Executable, config.UID+1); err == nil {
		t.Fatal("foreign owner accepted")
	}
	if err = os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err = darwinServiceInstalled(path, config.Executable, config.UID); err == nil {
		t.Fatal("writable plist accepted")
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(config.Home, "alias.plist")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err = darwinServiceInstalled(link, config.Executable, config.UID); err == nil {
		t.Fatal("symlink plist accepted")
	}
	if installed, err := darwinServiceInstalled(filepath.Join(config.Home, "absent"), config.Executable, config.UID); err != nil || installed {
		t.Fatalf("missing plist=%t %v", installed, err)
	}
}

// The one service's LaunchDaemon runs exactly `pb daemon`: a plist with more arguments (the old per-user unit's
// --config and --server, which nothing writes any more) is not Paperboat's and is never bootstrapped.
func TestDarwinInstalledDeclarationIsExactlyPbDaemon(t *testing.T) {
	executable := serviceExecutable(t)
	expected, err := endpointbinary.DaemonPathForRemoval(executable)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(shorttemp.Dir(t), hostservice.DaemonLabel+".plist")
	for _, test := range []struct {
		arguments []string
		installed bool
	}{
		{[]string{expected, "daemon"}, true},
		{[]string{expected, "daemon", "--server", "https://api.example.test"}, false},
		{[]string{expected, "daemon", "--config", "/Users/a/config.json"}, false},
	} {
		body, err := plist.Marshal(struct {
			Label     string   `plist:"Label"`
			Arguments []string `plist:"ProgramArguments"`
		}{hostservice.DaemonLabel, test.arguments}, plist.XMLFormat)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		installed, err := darwinServiceInstalled(path, executable, os.Geteuid())
		if installed != test.installed || (err == nil) != test.installed {
			t.Fatalf("%q: installed=%t err=%v", test.arguments, installed, err)
		}
	}
}
