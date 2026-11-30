//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func guardCommand(name string) *cobra.Command {
	root := &cobra.Command{Use: "pb"}
	parent := &cobra.Command{Use: name}
	root.AddCommand(parent)
	child := &cobra.Command{Use: "path"}
	parent.AddCommand(child)
	if name == "inbox" {
		return child
	}
	return parent
}

func fakeProc(t *testing.T, uid int, args ...string) {
	t.Helper()
	dir := t.TempDir()
	pid := filepath.Join(dir, "4242")
	if err := os.MkdirAll(pid, 0o755); err != nil {
		t.Fatal(err)
	}
	id := strconv.Itoa(uid)
	_ = os.WriteFile(filepath.Join(pid, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644)
	_ = os.WriteFile(filepath.Join(pid, "status"), []byte("Name:\tpb\nUid:\t"+id+"\t"+id+"\t"+id+"\t"+id+"\n"), 0o644)
	old := procRoot
	procRoot = dir
	t.Cleanup(func() { procRoot = old })
}

func publicMessage(err error) string {
	var usage usageError
	if errors.As(err, &usage) {
		return usage.publicMessage
	}
	return ""
}

func TestContainerRootGuardForegroundRefusesLoginAndSend(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the fake service state must be owned by a non-root uid")
	}
	stubForegroundLayout(t, 0)
	fakeProc(t, 0, "/nonexistent")
	for _, name := range []string{"login", "send"} {
		msg := publicMessage(containerRootGuard(guardCommand(name)))
		if !strings.Contains(msg, "Root cannot sign in or send") || !strings.Contains(msg, "-e HOME=/workspace <container> pb send") || strings.Contains(msg, "without signing in") {
			t.Fatalf("root pb %s in a foreground container: message %q", name, msg)
		}
	}
	for _, name := range []string{"inbox", "status"} {
		if err := containerRootGuard(guardCommand(name)); err != nil {
			t.Fatalf("root pb %s in a foreground container refused: %v", name, err)
		}
	}
	runtimeEUID = func() int { return os.Geteuid() }
	if err := containerRootGuard(guardCommand("send")); err != nil {
		t.Fatalf("the runtime user's pb send refused: %v", err)
	}
	runtimeEUID = func() int { return 0 }
	// root's pb inbox reads the foreground daemon's registration.
	if root, foreground, err := runtimeStateRoot(); err != nil || !foreground {
		t.Fatalf("runtimeStateRoot() = %q, %t, %v; want the foreground state", root, foreground, err)
	}
}

func TestContainerRootGuardUserModeDaemonNamesItsUser(t *testing.T) {
	stubForegroundLayout(t, 0)
	foregroundRuntimeRoot = func() string { return filepath.Join(t.TempDir(), "none") }
	fakeProc(t, 4711, "/home/pbuser/.local/bin/pb", "daemon", "--foreground")
	for _, name := range []string{"login", "send", "inbox"} {
		msg := publicMessage(containerRootGuard(guardCommand(name)))
		if !strings.Contains(msg, "uid 4711") || !strings.Contains(msg, "docker exec -u") {
			t.Fatalf("root pb %s with a uid-4711 daemon: message %q", name, msg)
		}
	}
	if err := containerRootGuard(guardCommand("status")); err != nil {
		t.Fatalf("root pb status refused: %v", err)
	}
	runtimeEUID = func() int { return 4711 }
	if err := containerRootGuard(guardCommand("send")); err != nil {
		t.Fatalf("non-root caller refused: %v", err)
	}
	runtimeEUID = func() int { return 0 }
	fakeProc(t, 0, "/usr/local/bin/pb", "daemon", "--foreground")
	if err := containerRootGuard(guardCommand("send")); err != nil {
		t.Fatalf("root daemon: root pb send refused: %v", err)
	}
	fakeProc(t, 4711, "/usr/bin/sleep", "daemon", "--foreground")
	if err := containerRootGuard(guardCommand("send")); err != nil {
		t.Fatalf("a non-pb process matched: %v", err)
	}
}
