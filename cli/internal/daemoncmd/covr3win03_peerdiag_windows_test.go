//go:build windows

package daemoncmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func covR3win03AssertEmptyAnswer(t *testing.T, answer procdiag.Answer) {
	t.Helper()
	if len(answer.Data) != 0 || answer.Truncated || answer.Drops != nil || answer.Version != "" {
		t.Fatalf("answer = %+v, want the empty answer", answer)
	}
}

// Outside the host child there is no endpoint in memory: peerDiagnostics must surface
// os.ErrNotExist, which the local daemon reports as "hostd not running here".
func TestCovR3Win03PeerDiagnosticsWithoutEndpointOnWindows(t *testing.T) {
	covDaemonCmdSetHostChildEndpoint(t, "", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	answer, err := peerDiagnostics(ctx, procdiag.ProcessHostd, procdiag.ItemVersion)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
	covR3win03AssertEmptyAnswer(t, answer)
}

// An endpoint hostdproto.NewClient refuses (pipe name in the wrong form, token not 32 bytes)
// propagates hostdproto.ErrSocketConfig; a well-formed endpoint with no listener propagates
// the dial failure. None of them is swallowed into an empty successful answer.
func TestCovR3Win03PeerDiagnosticsPropagatesRefusalsOnWindows(t *testing.T) {
	token32 := bytes.Repeat([]byte{7}, 32)
	validPipe := fmt.Sprintf(`\\.\pipe\paperboat-covr3win03-diag-%d`, os.Getpid())
	for _, test := range []struct {
		name       string
		socket     string
		token      []byte
		wantErr    error  // nil means: the propagated dial failure, checked by wantText
		wantText   string // substring of the dial error
		undialable bool
	}{
		{"pipe name in the wrong form", "paperboat-covr3win03-diag", token32, hostdproto.ErrSocketConfig, "", false},
		{"short token", validPipe, token32[:31], hostdproto.ErrSocketConfig, "", false},
		{"no listener", validPipe, token32, nil, "hostd lifecycle pipe connection failed", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			covDaemonCmdSetHostChildEndpoint(t, test.socket, test.token)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			answer, err := peerDiagnostics(ctx, procdiag.ProcessHostd, procdiag.ItemVersion)
			if err == nil {
				t.Fatal("err = nil, want the client/dial error propagated")
			}
			if test.undialable {
				if errors.Is(err, hostdproto.ErrSocketConfig) {
					t.Fatalf("err = %v, want the dial error, not ErrSocketConfig", err)
				}
				if !strings.Contains(err.Error(), test.wantText) {
					t.Fatalf("err = %v, want the dial failure containing %q", err, test.wantText)
				}
			} else if !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}
			covR3win03AssertEmptyAnswer(t, answer)
		})
	}
}
