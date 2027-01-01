package session

import (
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

type brokenResizeConn struct{ tunnel.Conn }

func (brokenResizeConn) Resize(uint16, uint16) error { return syscall.EPIPE }

func TestAFailedResizeIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	pushSize(brokenResizeConn{}, func() (uint16, uint16) { return 80, 24 })
	diagnosticstest.Wants(t, events(), `"message":"terminal resize failed"`, `"cause":"broken_pipe"`)
}
