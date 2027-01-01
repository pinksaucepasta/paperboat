package managedssh

import (
	"bytes"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
)

func TestARefusedSSHStreamIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	RefuseUnserved(&bytes.Buffer{}, "sshd_unreachable", syscall.ECONNREFUSED)
	diagnosticstest.Wants(t, events(), `"message":"SSH stream ended before its SSH server answered"`, `"reason":"sshd_unreachable"`, `"cause":"connection_refused"`)
}
