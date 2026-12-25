package rootupdate

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// defaultSettleLimit bounds how long ConfirmOrRollback waits, after the stability window, for the host's own report
// to be no worse than its pre-swap baseline (a snapshot still "starting", a degraded item that clears).
const defaultSettleLimit = 30 * time.Second

// Health is how the host child reports itself on its work socket (GET /v1/snapshot), as the updater compares it.
type Health struct {
	State    string   `json:"state"`
	Version  string   `json:"version"`
	Codes    []string `json:"codes,omitempty"` // its health items' codes
	Machines int      `json:"machines"`        // machines it lists (cached ones included)
}

// offlineCodes are the health items of a computer cut off from the Paperboat server (down or in maintenance) or the network (its relay path
// fails over then too): an update commits on them and the machine reconnects later (update matrix S11).
var offlineCodes = []string{"control_plane_unavailable", maintenance.Code, "network_down", "relay_failover"}

// signedOutCodes are the health items of a signed-out host and nothing else (localdaemon signedOutSnapshot).
var signedOutCodes = []string{"authentication_required"}

// subset reports every code in codes is one of allowed.
func subset(codes, allowed []string) bool {
	for _, code := range codes {
		if !slices.Contains(allowed, code) {
			return false
		}
	}
	return true
}

// baseline is the running host's report just before the swap; nil when it is not running or still starting, so
// there is nothing settled to compare with.
func (u *Updater) baseline(ctx context.Context) *Health {
	if u.deps.Probe == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, readyCallTimeout)
	defer cancel()
	health, err := u.deps.Probe(ctx)
	if err != nil || health.State == "starting" {
		return nil
	}
	return &health
}

// settle waits, at most SettleLimit, until the new version's own report is no worse than the baseline (notWorse).
// "" confirms; otherwise it is the reason the update rolls back. signedOut: the last report failed only on a lost
// sign-in, which an account change (a logout, a session revoked on the server) gives just as well as the new version.
func (u *Updater) settle(ctx context.Context, pending Pending) (reason string, signedOut bool) {
	if pending.Baseline == nil || u.deps.Probe == nil {
		return "", false
	}
	deadline := u.deps.Now().Add(u.deps.SettleLimit)
	for {
		if _, err := os.Lstat(statedir.OfflineFile()); err == nil {
			return "", false // switched off by its owner meanwhile (pb daemon stop): no host child reports, as at the start
		}
		callCtx, cancel := context.WithTimeout(ctx, readyCallTimeout)
		health, err := u.deps.Probe(callCtx)
		cancel()
		if err != nil {
			reason, signedOut = "the host process did not report its state: "+err.Error(), false
		} else if reason = notWorse(*pending.Baseline, health, pending.To); reason == "" {
			return "", false
		} else {
			signedOut = health.State == "awaiting_enrollment" && slices.Equal(health.Codes, signedOutCodes)
		}
		if ctx.Err() != nil || !u.deps.Now().Before(deadline) {
			return reason, signedOut
		}
		timer := time.NewTimer(u.deps.ReadyPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return reason, signedOut
		case <-timer.C:
		}
	}
}

// notWorse is the old baseline rule (5de27f71b6 updated/activation_unix.go unixParticipantReady): the host runs the
// new version and is ready, or no worse than before the swap: still awaiting enrollment, or degraded only by items it
// already had or by being cut off from the server, with no fewer machines listed. "" means it is not worse.
func notWorse(baseline, now Health, version string) string {
	degradedAsBefore := now.State == "degraded" && now.Machines >= baseline.Machines &&
		(subset(now.Codes, offlineCodes) || baseline.State == "degraded" && subset(now.Codes, baseline.Codes))
	switch {
	case now.Version != version:
		return fmt.Sprintf("the host process runs version %s, not %s", now.Version, version)
	case now.State == "ready",
		now.State == "awaiting_enrollment" && baseline.State == "awaiting_enrollment",
		degradedAsBefore:
		return ""
	case now.State == "degraded" && now.Machines < baseline.Machines:
		return fmt.Sprintf("version %s lists %d of the %d machines listed before the update", version, now.Machines, baseline.Machines)
	case now.State == "degraded":
		return fmt.Sprintf("version %s came up degraded (%s)", version, degradedSteps(now.Codes))
	}
	return fmt.Sprintf("the host process is %s on version %s", strings.ReplaceAll(now.State, "_", " "), version)
}

// degradedSteps names the failing health items for the rollback reason (old supplied_validate_unix.go:71).
func degradedSteps(codes []string) string {
	var names []string
	for _, code := range codes {
		if name := strings.ReplaceAll(code, "_", " "); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "no health item reported"
	}
	return strings.Join(names, ", ")
}
