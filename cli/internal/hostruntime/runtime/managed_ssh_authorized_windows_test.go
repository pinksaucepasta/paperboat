//go:build windows

package runtime

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

type recordingWindowsAuthorizedKeysClient struct {
	signed   string
	deadline bool
	changed  bool
	err      error
}

func (c *recordingWindowsAuthorizedKeysClient) ReconcileAuthorizedKeys(ctx context.Context, signed string) (bool, error) {
	_, c.deadline = ctx.Deadline()
	c.signed = signed
	return c.changed, c.err
}

func TestWindowsManagedSSHDelegatesAuthorizedKeysToPrivilegedHostService(t *testing.T) {
	previous := newWindowsAuthorizedKeysClient
	t.Cleanup(func() { newWindowsAuthorizedKeysClient = previous })
	recorder := &recordingWindowsAuthorizedKeysClient{changed: true}
	newWindowsAuthorizedKeysClient = func(timeout time.Duration) (windowsAuthorizedKeysClient, error) {
		if timeout != 5*time.Second {
			t.Fatalf("timeout=%s", timeout)
		}
		return recorder, nil
	}
	// The host service gets the signed token as it came, never the claims: it verifies the token itself.
	set := &managedSSHCASet{signed: "header.claims.signature"}
	root := filepath.Join(hostinstall.WindowsProgramDataRoot(), "ssh")
	changed, err := reconcilePlatformAuthorizedKeys(root, 0, set)
	if err != nil || !changed || !recorder.deadline || recorder.signed != set.signed {
		t.Fatalf("changed=%t deadline=%t signed=%q err=%v", changed, recorder.deadline, recorder.signed, err)
	}
	if _, err := reconcilePlatformAuthorizedKeys(root, 0, nil); err != nil || recorder.signed != "" {
		t.Fatalf("removing every CA sent %q: %v", recorder.signed, err)
	}
	if _, err := reconcilePlatformAuthorizedKeys(`C:\Users\Tester\.ssh`, 0, set); err == nil {
		t.Fatal("owner-selected authorized-keys root was accepted")
	}
}
