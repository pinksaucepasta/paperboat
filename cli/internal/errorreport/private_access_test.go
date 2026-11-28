package errorreport

import (
	"context"
	"net"
	"syscall"
	"testing"
)

func TestPrivateAccessFaultsKeepTheirCodeAndStage(t *testing.T) {
	reset := &net.OpError{Op: "read", Err: syscall.ECONNRESET}
	for _, test := range []struct {
		component, operation, stage, step string
		err                               error
		code                              string
	}{
		{"pb", "connect", "peer_connect", "dial", net.ErrClosed, "private_access_dial_failed"},
		{"pb", "connect", "delivery", "copy", reset, "private_access_reset"},
		{"paperboat-daemon", "local_gateway", "delivery", "copy", net.ErrClosed, "private_access_copy_failed"},
	} {
		fault := ProjectFault(context.Background(), test.component, test.operation, test.stage, PrivateAccessCode(test.step, test.err), test.err)
		if fault.Code != test.code || fault.Stage != test.stage || fault.SupportReference == "" {
			t.Fatalf("fault = %+v, want code %s stage %s", fault, test.code, test.stage)
		}
	}
}
