//go:build windows

package hostinstall

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func TestCleanUserHomeRemovesAnEmptyInboxAndKeepsReceivedFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, "Paperboat", "Inbox", "from-laptop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, "Paperboat")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty Inbox kept: %v", err)
	}
	file := filepath.Join(home, "Paperboat", "Inbox", "report.pdf")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("a received file was removed: %v", err)
	}
}

func TestCleanUserHomeRefusesALinkedProfile(t *testing.T) {
	base := t.TempDir()
	target, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, output)
	}
	t.Setenv("USERPROFILE", link)
	if err := CleanUserHome(); err == nil {
		t.Fatal("a profile that is a junction was cleaned")
	}
}

func TestLoginUserHomeOfAnotherAccountIsLeftAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	inboxDir := filepath.Join(home, "Paperboat", "Inbox")
	if err := os.MkdirAll(inboxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cleanLoginUserHome(statedir.Install{LoginUser: "other", SID: "S-1-5-21-1-2-3-1001"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inboxDir); err != nil {
		t.Fatalf("another account's profile was touched: %v", err)
	}
}
