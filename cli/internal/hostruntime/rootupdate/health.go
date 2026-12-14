package rootupdate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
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
	// OfflineOnly: its only health item is that the Paperboat server or the network cannot be reached.
	OfflineOnly bool `json:"offline_only,omitempty"`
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
// "" confirms; otherwise it is the reason the update rolls back.
func (u *Updater) settle(ctx context.Context, pending Pending) string {
	if pending.Baseline == nil || u.deps.Probe == nil {
		return ""
	}
	deadline := u.deps.Now().Add(u.deps.SettleLimit)
	for {
		callCtx, cancel := context.WithTimeout(ctx, readyCallTimeout)
		health, err := u.deps.Probe(callCtx)
		cancel()
		reason := ""
		if err != nil {
			reason = "the host process did not report its state: " + err.Error()
		} else if reason = notWorse(*pending.Baseline, health, pending.To); reason == "" {
			return ""
		}
		if ctx.Err() != nil || !u.deps.Now().Before(deadline) {
			return reason
		}
		timer := time.NewTimer(u.deps.ReadyPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return reason
		case <-timer.C:
		}
	}
}

// notWorse is the old baseline rule (5de27f71b6 updated/activation_unix.go unixParticipantReady): the host runs the
// new version and is ready, or no worse than before the swap: still awaiting enrollment, already degraded on this
// computer, or only cut off from the server with no fewer machines listed. "" means it is not worse.
func notWorse(baseline, now Health, version string) string {
	switch {
	case now.Version != version:
		return fmt.Sprintf("the host process runs version %s, not %s", now.Version, version)
	case now.State == "ready",
		now.State == "awaiting_enrollment" && baseline.State == "awaiting_enrollment",
		now.State == "degraded" && baseline.State == "degraded" && !baseline.OfflineOnly,
		now.State == "degraded" && now.OfflineOnly && now.Machines >= baseline.Machines:
		return ""
	case now.State == "degraded" && now.OfflineOnly:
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
