package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

// L20: root's uninstall resolves the login user's Inbox from the install record (not root's home), and names it when
// it holds received files, without deleting anything in the home.
func TestRootUninstallNamesTheLoginUsersKeptInbox(t *testing.T) {
	home := t.TempDir()
	paths := inboxesOf(statedir.Install{LoginUser: "alice", UID: 1000, Home: home})
	want := filepath.Join(home, "Paperboat", "Inbox")
	if !slices.Equal(paths, []string{want}) {
		t.Fatalf("inbox paths %v, want %v", paths, want)
	}
	if err := os.MkdirAll(want, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(want, "report.pdf"), []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if kept := inbox.Kept(paths); !slices.Equal(kept, []string{want}) {
		t.Fatalf("kept %v", kept)
	}
	for _, home := range []string{"", "relative", "/"} {
		if got := inboxesOf(statedir.Install{LoginUser: "alice", UID: 1000, Home: home}); got != nil {
			t.Fatalf("home %q gave %v", home, got)
		}
	}
}
