package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

// Root's uninstall names the folder the login user's own pb says, and the default when that pb cannot answer.
func TestRootUninstallAsksTheLoginUsersPbForTheInbox(t *testing.T) {
	home := t.TempDir()
	previousInstall, previousOutput := readInstall, loginUserOutput
	t.Cleanup(func() { readInstall, loginUserOutput = previousInstall, previousOutput })
	readInstall = func() (statedir.Install, error) {
		return statedir.Install{LoginUser: "alice", UID: 1000, Home: home}, nil
	}
	chosen := filepath.Join(home, "incoming")
	for answer, want := range map[string]string{chosen + "\n": chosen, "relative": inbox.DefaultBelow(home), "/": inbox.DefaultBelow(home), "": inbox.DefaultBelow(home)} {
		loginUserOutput = func(context.Context, string, ...string) ([]byte, error) {
			if answer == "" {
				return nil, errors.New("not added to an account")
			}
			return []byte(answer), nil
		}
		if got := loginUserInboxes(t.Context()); !slices.Equal(got, []string{want}) {
			t.Fatalf("answer %q gave %v, want %q", answer, got, want)
		}
	}
}

// L20: root's uninstall resolves the login user's Inbox from the install record (not root's home), and names it when
// it holds received files, without deleting anything in the home.
func TestRootUninstallNamesTheLoginUsersKeptInbox(t *testing.T) {
	home := t.TempDir()
	paths := inboxesOf(statedir.Install{LoginUser: "alice", UID: 1000, Home: home})
	want := inbox.DefaultBelow(home)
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
