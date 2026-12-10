//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInventoryQueryFailureKeepsCauseWithoutTranscript(t *testing.T) {
	const privateTranscript = "private inventory path C:\\Users\\Alice\\OpenSSH\\sshd.exe"
	cause := errors.New("inventory query failed")
	_, err := collectInventory(context.Background(), Config{Runner: verificationOutputRunner{
		output: []byte(privateTranscript), err: cause,
	}})
	if !errors.Is(err, cause) || !unavailable(err) {
		t.Fatalf("inventory error = %v, want unavailable with the runner cause", err)
	}
	if strings.Contains(err.Error(), privateTranscript) {
		t.Fatalf("inventory error exposed command output: %v", err)
	}
}

func TestUndecodableInventoryIsUnavailable(t *testing.T) {
	_, err := collectInventory(context.Background(), Config{Runner: verificationOutputRunner{output: []byte("WARNING: not JSON")}})
	if !unavailable(err) {
		t.Fatalf("inventory error = %v, want unavailable", err)
	}
}

func TestSharedStateWithoutInventoryIsUnavailable(t *testing.T) {
	root := t.TempDir()
	_, err := Setup(context.Background(), Config{Platform: "windows", InstallRoot: filepath.Join(root, "OpenSSH"), StateRoot: filepath.Join(root, "state"), ApprovedVersion: ApprovedVersion, ExpectedPublisher: "Microsoft", Port: 38222, Runner: noPackageClientRunner{}})
	if !unavailable(err) {
		t.Fatalf("shared state error = %v, want unavailable", err)
	}
	if _, statErr := os.Lstat(filepath.Join(root, "state")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("skipped OpenSSH left state behind: %v", statErr)
	}
}
