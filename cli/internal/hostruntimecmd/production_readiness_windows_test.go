//go:build windows

package hostruntimecmd

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Nothing on Windows says the machine runtime is ready before hostd has its credential: the host child's
// hostd refuses without its 32-byte capability token before it writes "pb daemon hostd ready".
func TestProductionRunDoesNotClaimReadinessWithoutHostdCredentials(t *testing.T) {
	var output bytes.Buffer
	config := HostChildHostd{
		Socket:     `\\.\pipe\PaperboatHostd-test-no-credentials`,
		StateDir:   filepath.Join(t.TempDir(), "hostd"),
		Executable: filepath.Join(t.TempDir(), "pb.exe"),
		Ready:      func() { t.Error("the host child was told hostd serves") },
	}
	for name, token := range map[string][]byte{"none": nil, "short": bytes.Repeat([]byte{0x5a}, 31), "long": bytes.Repeat([]byte{0x5a}, 33)} {
		output.Reset()
		config.Token = token
		err := RunHostChildHostd(context.Background(), &output, config)
		if err == nil || !strings.Contains(err.Error(), "capability token") || output.Len() != 0 {
			t.Fatalf("%s token: err=%v output=%q, want the credential refusal and no readiness", name, err, output.String())
		}
	}
	// With a token the same paths get past the credential check (to the missing executable), so the refusals above
	// were the token's.
	output.Reset()
	config.Token = bytes.Repeat([]byte{0x5a}, 32)
	if err := RunHostChildHostd(context.Background(), &output, config); err == nil || strings.Contains(err.Error(), "capability token") || output.Len() != 0 {
		t.Fatalf("token present: err=%v output=%q, want the executable refusal", err, output.String())
	}
}
