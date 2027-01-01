package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// A completed helper's directory goes once the program in it ended, with its parent and its next-sign-in command.
func TestCompletedHelperDirectoryIsRemovedAfterTheHelperEnds(t *testing.T) {
	const key = `Software\PaperboatHelperDirectoryTest`
	t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, key) })
	ctx := withWindowsUninstallDependencies(t.Context(), func(d *windowsUninstallDependencies) { d.runOnceKey = key })
	base, err := os.MkdirTemp("", "pb & (x)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	parent := filepath.Join(base, "Paperboat Uninstall")
	directory := filepath.Join(parent, "0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := protectWindowsUninstallPath(directory, true); err != nil {
		t.Fatal(err)
	}
	// A system program stands in for the helper: it runs from the directory until it is ended.
	helper := filepath.Join(directory, "paperboat-uninstall-helper.exe")
	if err := copyWindowsUninstallHelper(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), helper); err != nil {
		t.Fatal(err)
	}
	running := exec.Command(helper, "-n", "60", "127.0.0.1")
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Process.Kill(); _ = running.Wait() })
	if err := scheduleWindowsUninstallDirectoryRemoval(ctx, directory); err != nil {
		t.Fatal(err)
	}
	if err := startWindowsUninstallDirectoryRemoval(ctx, directory, 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("the running helper: %v", err)
	}
	_ = running.Process.Kill()
	_ = running.Wait()
	gone := func() bool {
		_, err := os.Stat(parent)
		run, keyErr := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		defer run.Close()
		_, _, valueErr := run.GetStringValue(windowsUninstallRunOnceName(directory))
		return errors.Is(err, os.ErrNotExist) && errors.Is(valueErr, registry.ErrNotExist)
	}
	for deadline := time.Now().Add(20 * time.Second); !gone(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the directory, its parent or its next-sign-in command is still there")
		}
	}
	if err := startWindowsUninstallDirectoryRemoval(ctx, `C:\unrelated`, 0); err == nil {
		t.Fatal("removal of a directory pb did not create was started")
	}
}
