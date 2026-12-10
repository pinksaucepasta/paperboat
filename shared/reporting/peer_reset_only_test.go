package reporting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
)

// A reset is "the network's doing" only when every terminal branch is a reset or an orderly end.
func TestProjectPeerResetOnly(t *testing.T) {
	reset := &net.OpError{Op: "read", Err: syscall.ECONNRESET}
	for name, test := range map[string]struct {
		err  error
		want bool
	}{
		"reset":                     {reset, true},
		"wrapped reset":             {fmt.Errorf("copy: %w", reset), true},
		"broken pipe":               {&net.OpError{Op: "write", Err: syscall.EPIPE}, true},
		"reset and canceled":        {errors.Join(context.Canceled, reset), true},
		"reset and closed":          {errors.Join(io.EOF, net.ErrClosed, reset), true},
		"no reset":                  {context.Canceled, false},
		"our failure with a reset":  {errors.Join(errors.New("frame decode"), reset), false},
		"timeout with a reset":      {errors.Join(syscall.ETIMEDOUT, reset), false},
		"opaque wrapper with reset": {fmt.Errorf("%v", reset), false},
		"nil":                       {nil, false},
	} {
		if got := peerResetOnly(test.err); got != test.want {
			t.Errorf("%s: peerResetOnly = %v, want %v", name, got, test.want)
		}
	}
	if !Project(reset, Options{}).PeerResetOnly {
		t.Error("Project did not set PeerResetOnly")
	}
}
