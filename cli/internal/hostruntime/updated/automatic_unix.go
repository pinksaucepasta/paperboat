//go:build darwin || linux

package updated

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

func (s *Service) automaticCheck(ctx context.Context) (autoupdate.Result, error) {
	if err := s.requireCommittedSource(); err != nil {
		if errors.Is(err, ErrInstallationPending) {
			return autoupdate.Result{}, nil
		}
		return autoupdate.Result{}, err
	}
	if s.config.Active.LocalSource != nil && s.config.Active.LocalSource.Distribution == installsource.Custom {
		return autoupdate.Result{Version: s.currentManager().ActiveVersion()}, nil
	}
	// The automatic updater acts only on a running, signed-in machine (user decision 2026-12-07; Tailscale, NetBird
	// and Pangolin update only a running client). A stopped, disabled or signed-out machine is left as it is, with no
	// download and no failure, and checked again soon: it updates once it runs and is signed in, or by `pb update`.
	// A probe that cannot answer does not block: the updater must still repair a broken app.
	if probe, err := probeParticipants(ctx, s.config.Participants); err == nil && !automaticUpdateEligible(probe) {
		return autoupdate.Result{Version: s.currentManager().ActiveVersion(), Deferred: true}, nil
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, maxUpdateControlTimeout)
	defer cancel()
	s.reevaluateActivePolicy(ctx)
	settings, err := machineUpdateSettings(s.config.StateRoot, s.config.AutomaticUpdates, nil)
	if err != nil {
		return autoupdate.Result{}, err
	}
	if !settings.Enabled {
		lock, err := unixActivationLock(s.config.StateRoot)
		if errors.Is(err, ErrActivationPending) {
			// As the download path below: an activation in progress is not a failed check (no backoff).
			return autoupdate.Result{Version: s.currentManager().ActiveVersion()}, nil
		}
		if err != nil {
			return autoupdate.Result{}, err
		}
		// As downloadWithResolver: no release lookup while an activation's handoff exists (Service.Check says why),
		// and none under the activation lock (offline it refused local updates as busy).
		handoff, err := readUnixHandoff(s.config.StateRoot)
		if closeErr := lock.Close(); err != nil || closeErr != nil {
			return autoupdate.Result{}, errors.Join(err, closeErr)
		}
		if handoff != nil && !handoff.ActiveTerminalBusy { // a terminal-busy deferral holds no stability gate
			return autoupdate.Result{Version: s.currentManager().ActiveVersion()}, nil
		}
		result, err := resolveRelease(ctx, s.currentManager().ActiveVersion(), s.source.Resolve)
		return autoupdate.Result{Version: result.Version}, err
	}
	statePath := filepath.Join(s.config.StateRoot, "maintenance.json")
	// Download ahead of the window, retaining normal cohort eligibility. The
	// same exact verified candidate is reused by preparation and activation.
	candidate, err := s.downloadWithResolver(ctx, s.source.Resolve, false)
	if errors.Is(err, ErrActivationPending) {
		return autoupdate.Result{Version: s.currentManager().ActiveVersion()}, nil
	}
	if err != nil {
		return autoupdate.Result{}, err
	}
	result := autoupdate.Result{Version: s.currentManager().ActiveVersion()}
	if candidate.ID != "" {
		result.Version = candidate.Version
	}
	// The download can take a while and settings change meanwhile: decide on the settings as they are now.
	if settings, err = machineUpdateSettings(s.config.StateRoot, s.config.AutomaticUpdates, nil); err != nil {
		return result, err
	}
	active := s.config.Active.SHA256
	now := time.Now() // after the download, which can take a while: the window is decided and recorded on one clock
	// Read after the download too: a settings change meanwhile records the window it was kept through.
	state, err := autoupdate.LoadMaintenanceState(statePath)
	if err != nil {
		return result, err
	}
	if due, err := settings.Due(statePath, now, state, active); !due || err != nil {
		return result, err
	}
	if candidate.ID == "" {
		logWindowEnded("no update available", settings, result.Version)
		return result, autoupdate.SaveMaintenanceState(statePath, settings, now, false, active)
	}
	// The owner may have stopped or signed out the machine while the download ran: no activation, the window stays due.
	if probe, err := probeParticipants(ctx, s.config.Participants); err == nil && !automaticUpdateEligible(probe) {
		return autoupdate.Result{Version: s.currentManager().ActiveVersion(), Deferred: true}, nil
	}
	if err := autoupdate.SaveMaintenanceState(statePath, settings, now, true, active); err != nil {
		return result, err
	}
	before := s.currentManager().ActiveVersion()
	installed, err := s.queueActivationWithApproval(ctx, candidate.ID, false, false)
	if err != nil {
		return result, err
	}
	result.Version, result.Updated = installed.Version, installed.Updated
	// A started activation returns the candidate's version (Updated stays false until the helper reports back).
	if !installed.Updated && installed.Version == before {
		logWindowEnded("activation did not start (no release for this machine, or an activation already in progress)", settings, installed.Version)
	}
	return result, autoupdate.SaveMaintenanceState(statePath, settings, now, false, active)
}

// automaticUpdateEligible is a machine the automatic updater may act on: its daemon runs, its service is enabled, and
// it is signed in (signed out, removed and revoked machines all wait for enrollment).
func automaticUpdateEligible(probe UnixParticipantProbe) bool {
	return probe.Running && probe.Enabled && probe.State != "awaiting_enrollment"
}
