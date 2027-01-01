//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
)

// The carrier records what the network or the other device did to a terminal, and nothing that someone chose.
func TestALostPeerTerminalIsRecordedUnlessItsClientGaveItUp(t *testing.T) {
	ctx := native.ContextWithPeer(t.Context(), &native.Session{})
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"closed", nil, ""},
		{"given up while attaching", &quic.StreamError{ErrorCode: native.StreamAborted, Remote: true}, ""},
		{"refused by the host", &protocol.Error{Code: protocol.InvalidFrame}, ""},
		{"silent", &quic.IdleTimeoutError{}, "no_reply"},
		{"another process answers", &quic.StatelessResetError{}, "other_process"},
		{"reset", &quic.StreamError{ErrorCode: 9, Remote: true}, "reset"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got errorreport.Fault
			defer errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { got = f })()
			reportLostPeerTerminal(ctx, t.Name(), time.Now(), errors.Join(c.err))
			if got.ErrorType != c.want || c.want != "" && !slices.Contains(got.ErrorChain, "path_unknown") {
				t.Fatalf("recorded %q %v, want %q", got.ErrorType, got.ErrorChain, c.want)
			}
		})
	}
}
