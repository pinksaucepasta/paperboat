//go:build !windows

package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// The macOS install's certificate prompt (golden 2026-12-17, the user's Mac: install never asked, then said the
// certificate wasn't approved). It asks only once the guard is up with a domain and trust is not ready, waits a
// bounded time for a fresh guard, and says what happened in every case.
func TestAskTrustAtScreen(t *testing.T) {
	oldStatus, oldRequest, oldWait, oldPoll := trustGuardStatus, requestTrust, trustGuardWait, trustGuardPoll
	t.Cleanup(func() {
		trustGuardStatus, requestTrust, trustGuardWait, trustGuardPoll = oldStatus, oldRequest, oldWait, oldPoll
	})
	trustGuardWait, trustGuardPoll = 50*time.Millisecond, time.Millisecond
	untrusted := machineguard.RuntimeStatus{Ready: true, DefaultBrowserDomain: "example.test"}
	for _, c := range []struct {
		name     string
		statuses []machineguard.RuntimeStatus // nil entries are probe errors; the last one repeats
		answer   error
		asked    bool
		says     string
	}{
		{name: "trusted", statuses: []machineguard.RuntimeStatus{{Ready: true, DefaultBrowserDomain: "example.test", TrustReady: true}}},
		{name: "fresh guard then approved", statuses: []machineguard.RuntimeStatus{{}, untrusted}, asked: true},
		{name: "dialog unanswered", statuses: []machineguard.RuntimeStatus{untrusted}, answer: &adminapi.Error{Code: adminapi.CodeTrustPending}, asked: true},
		{name: "trust failed", statuses: []machineguard.RuntimeStatus{untrusted}, answer: errors.New("keychain refused"), asked: true, says: "keychain refused"},
		{name: "guard never ready", statuses: []machineguard.RuntimeStatus{{}}, says: "did not answer in time"},
	} {
		t.Run(c.name, func(t *testing.T) {
			probes, asked := 0, false
			trustGuardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
				status := c.statuses[min(probes, len(c.statuses)-1)]
				probes++
				if !status.Ready {
					return status, errors.New("guard socket not open yet")
				}
				return status, nil
			}
			requestTrust = func(context.Context) error { asked = true; return c.answer }
			said := covHostCmdCaptureStderr(t, func() { askTrustAtScreen(t.Context()) })
			if asked != c.asked {
				t.Fatalf("asked for trust = %v, want %v (stderr %q)", asked, c.asked, said)
			}
			if c.says != "" && !strings.Contains(said, c.says) {
				t.Fatalf("stderr %q must say %q", said, c.says)
			}
			if c.says == "" && strings.Contains(said, "could not") {
				t.Fatalf("stderr %q reports a failure that did not happen", said)
			}
		})
	}
}
