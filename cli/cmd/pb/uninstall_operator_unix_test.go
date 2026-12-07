//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
	"github.com/spf13/cobra"
)

// sudo pb uninstall runs with root's HOME (or keeps the operator's): the operator's own files are removed as the
// operator, found through the account's home, and root's environment comes back afterwards.
func TestRemoveOperatorStateRemovesTheOperatorsOwnFiles(t *testing.T) {
	originalBecome, originalCleanup := becomeAccount, cleanupOperatorAddresses
	t.Cleanup(func() { becomeAccount, cleanupOperatorAddresses = originalBecome, originalCleanup })
	var became int
	becomeAccount = func(account uninstallAccount) error { became = account.uid; return nil }
	cleanupOperatorAddresses = func(context.Context) error { return nil }
	t.Cleanup(xdg.Reload) // first, so it runs last: after t.Setenv put the process's own HOME and XDG_* back
	t.Setenv("HOME", t.TempDir())
	rootHome := os.Getenv("HOME")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(rootHome, "xdg"))
	operator := uninstallAccount{uid: os.Geteuid(), gid: os.Getegid(), name: "operator", home: t.TempDir()}
	if err := os.Chmod(operator.home, 0o700); err != nil { // the SSH cleanup wants a home only its owner writes
		t.Fatal(err)
	}

	leave := operator.enter()
	configDir, configErr := userpaths.Config("paperboat")
	stateDir, stateErr := userpaths.State("paperboat")
	leave()
	if configErr != nil || stateErr != nil {
		t.Fatal(configErr, stateErr)
	}
	files := []string{filepath.Join(configDir, "config.json"), filepath.Join(configDir, "credentials-location.json"), filepath.Join(stateDir, "daemon.lock")}
	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := &cobra.Command{}
	command.SetContext(context.Background())
	if err := removeOperatorState(command, operator, nil); err != nil {
		t.Fatal(err)
	}
	if became != operator.uid {
		t.Fatalf("removed as uid %d, want the operator %d", became, operator.uid)
	}
	for _, file := range files {
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Errorf("%s was left behind: %v", file, err)
		}
	}
	if os.Getenv("HOME") != rootHome || os.Getenv("XDG_CONFIG_HOME") != filepath.Join(rootHome, "xdg") {
		t.Fatalf("environment not restored: HOME=%q XDG_CONFIG_HOME=%q", os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME"))
	}
}

// Root cannot use the operator's credential files ("account credentials are unavailable"), so the record is removed
// by a pb running as the operator, with the operator's directories and not root's.
func TestServerRecordIsRemovedAsTheOperator(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/var/root/xdg")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	command := &cobra.Command{}
	command.Flags().String("server", "", "")
	command.Flags().String("config", "", "")
	if err := command.Flags().Set("server", "https://api.example"); err != nil {
		t.Fatal(err)
	}
	operator := uninstallAccount{uid: 501, gid: 20, name: "operator", home: "/Users/operator"}
	child := operatorServerRecordCommand(context.Background(), command, "/usr/local/bin/pb", operator)
	if want := []string{"/usr/local/bin/pb", "uninstall", operatorServerRecordName, "--server", "https://api.example"}; !slices.Equal(child.Args, want) {
		t.Fatalf("arguments %q", child.Args)
	}
	credential := child.SysProcAttr.Credential
	if credential.Uid != 501 || credential.Gid != 20 || !slices.Equal(credential.Groups, []uint32{20}) {
		t.Fatalf("credential %+v", credential)
	}
	environment := strings.Join(child.Env, "\n")
	if !strings.Contains(environment, "HOME=/Users/operator") || !strings.Contains(environment, "HTTPS_PROXY=http://proxy.example:3128") || strings.Contains(environment, "XDG_") {
		t.Fatalf("environment %q", child.Env)
	}
	found, _, err := uninstallCommand().Find([]string{operatorServerRecordName})
	if err != nil || found.Name() != operatorServerRecordName || !found.Hidden {
		t.Fatalf("the command the child runs is missing: %v", err)
	}
}
