//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/admission"
)

// Managed SSH refusals of an admitted stream are typed flow denials; other failures are not access refusals.
func TestSSHDenialNamesLoginAndRevokedRefusals(t *testing.T) {
	for err, want := range map[error]string{
		managedssh.ErrSSHLoginNotAllowed:                             "login_not_allowed",
		managedssh.ErrSSHAccessRevoked:                               "revoked",
		errors.Join(errors.New("x"), managedssh.ErrSSHAccessRevoked): "revoked",
		managedssh.ErrSSHHostStale:                                   "unavailable",
		managedssh.ErrSSHSessionsOpen:                                "",
		nil:                                                          "",
	} {
		if got := sshDenial(err); got != want {
			t.Errorf("sshDenial(%v) = %q, want %q", err, got, want)
		}
	}
}

// A stream the worker did not open is refused: its flow is denied, revoked when its authority was withdrawn.
func TestDispatchDenialReason(t *testing.T) {
	for err, want := range map[error]string{
		admission.ErrRevoked:                         "revoked",
		fmt.Errorf("open: %w", admission.ErrRevoked): "revoked",
		server.ErrStreamAuthorization:                "unavailable",
		errors.New("worker down"):                    "unavailable",
	} {
		if got := dispatchDenial(err); got != want {
			t.Errorf("dispatchDenial(%v) = %q, want %q", err, got, want)
		}
	}
}

// The production owner's refusal hook reaches the usage recorder's flow log: without it every host refusal is lost.
func TestNativeOwnerRefusalsReachTheFlowLog(t *testing.T) {
	dir := t.TempDir()
	recorder, err := bandwidth.Open(filepath.Join(dir, "usage.json"), &hostUsageSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	config := withUsage(recorder, native.Config{})
	if config.MeterIncoming == nil || config.DenyIncoming == nil {
		t.Fatal("the owner config lacks the usage hooks")
	}
	config.DenyIncoming(native.DeniedStream{PeerAccountID: "account", PeerEndpointID: "endpoint", Consumer: "ssh", Target: "deploy", Reason: native.DenyLoginNotAllowed, Carriage: (&tailnet.Authority{}).PeerCarriage("endpoint")})
	if err := recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "usage-flows.json"))
	if err != nil || !strings.Contains(string(saved), `"login_not_allowed"`) || !strings.Contains(string(saved), `"endpoint"`) {
		t.Fatalf("flow log %s, %v", saved, err)
	}
}
