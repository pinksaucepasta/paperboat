//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/spf13/cobra"
)

// `sudo pb uninstall` removes the server record with the login user's sign-in (old operatorServerRecordCommand,
// 5de27f71b6 uninstall_operator_unix.go:106): root's own credential store has none, so in-process the record was
// always kept.
func TestRootUninstallRemovesTheServerRecordAsTheLoginUser(t *testing.T) {
	account := statedir.Install{LoginUser: "alice", UID: 1000, GID: 1001, Home: "/home/alice"}
	previousUser, previousAs := serverRecordLoginUser, removeServerRecordAs
	t.Cleanup(func() { serverRecordLoginUser, removeServerRecordAs = previousUser, previousAs })
	serverRecordLoginUser = func() (statedir.Install, bool) { return account, true }
	var ranAs []statedir.Install
	removeServerRecordAs = func(_ *command.Context, as statedir.Install) string { ranAs = append(ranAs, as); return "" }
	ctx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.disconnectMachine = func(*command.Context) error { t.Fatal("root disconnected with its own credential store"); return nil }
	})
	if notice := removeOwnServerRecord(&command.Context{Context: ctx}); notice != "" || len(ranAs) != 1 || ranAs[0] != account {
		t.Fatalf("notice %q, ran as %+v", notice, ranAs)
	}

	parent := &cobra.Command{Use: "uninstall"}
	parent.Flags().String("config", "/home/alice/.config/paperboat/other.json", "")
	parent.Flags().String("server", "", "")
	t.Setenv("HTTPS_PROXY", "http://proxy.example.test:3128")
	t.Setenv("PAPERBOAT_TOKEN_FILE", "/root/secret")
	child := serverRecordCommand(context.Background(), actionContext(parent, nil), "/usr/local/bin/pb", account)
	if want := []string{"/usr/local/bin/pb", "uninstall", serverRecordCommandName, "--config", "/home/alice/.config/paperboat/other.json"}; !slices.Equal(child.Args, want) {
		t.Fatalf("args = %q, want %q", child.Args, want)
	}
	relative := &cobra.Command{Use: "uninstall"}
	relative.Flags().String("config", "custom.json", "")
	relative.Flags().String("server", "", "")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got := serverRecordCommand(context.Background(), actionContext(relative, nil), "/usr/local/bin/pb", account).Args; got[len(got)-1] != filepath.Join(wd, "custom.json") {
		t.Fatalf("a relative --config must reach the step (run in /) as an absolute path: %q", got)
	}
	credential := child.SysProcAttr.Credential
	if credential == nil || credential.Uid != 1000 || credential.Gid != 1001 || !slices.Equal(credential.Groups, []uint32{1001}) || child.Dir != "/" {
		t.Fatalf("the step does not run as the login user: %+v dir %q", credential, child.Dir)
	}
	env := strings.Join(child.Env, "\n")
	for _, want := range []string{"HOME=/home/alice", "USER=alice", "LOGNAME=alice", "HTTPS_PROXY=http://proxy.example.test:3128"} {
		if !slices.Contains(child.Env, want) {
			t.Fatalf("env lacks %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "PAPERBOAT_TOKEN_FILE") || strings.Contains(env, "/root") {
		t.Fatalf("root's environment leaked into the login user's step:\n%s", env)
	}
}

// The hidden step prints the notice the root uninstall shows, and never fails.
func TestServerRecordStepPrintsTheNotice(t *testing.T) {
	previousUser := serverRecordLoginUser
	t.Cleanup(func() { serverRecordLoginUser = previousUser })
	serverRecordLoginUser = func() (statedir.Install, bool) { return statedir.Install{}, false } // the step runs as the login user
	ctx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.disconnectMachine = func(*command.Context) error { return context.DeadlineExceeded }
	})
	root := uninstallCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetArgs([]string{serverRecordCommandName})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "record was not removed") {
		t.Fatalf("output = %q", out.String())
	}
}
