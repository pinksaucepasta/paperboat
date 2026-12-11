//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// os/exec copies a child's stdout with io.Copy, which uses a destination's ReadFrom when it has one.
// limitedBuffer embeds bytes.Buffer, so its promoted ReadFrom bypasses the 64 KiB limit in Write:
// RunUserDir must still refuse output over userDirOutputLimit.
func TestCovLimitedBufferRunUserDirRefusesOverLimitOutput(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "pb")
	body := "#!/bin/sh\nawk 'BEGIN{for(i=0;i<70000;i++)printf \"x\"}'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	account := func(statedir.Install) (childAccount, error) {
		return childAccount{Name: "self", UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Home: dir}, nil
	}
	platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard, account: account}
	out, err := platform.RunUserDir(context.Background(), statedir.Install{LoginUser: "self", Home: dir}, "ensure", nil)
	if out != nil {
		t.Fatalf("over-limit output was returned (%d bytes)", len(out))
	}
	if err == nil || !strings.Contains(err.Error(), "printed more than 65536") {
		t.Fatalf("RunUserDir error = %v, want a refusal naming the 65536-byte limit", err)
	}
}
