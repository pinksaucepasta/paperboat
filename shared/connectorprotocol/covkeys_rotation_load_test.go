package connectorprotocol

import (
	"context"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"
)

func covKeysLoadRotation(t *testing.T, store *MemoryRotationPersistence, plan RotationPlan) RotationResume {
	t.Helper()
	resume, err := store.LoadCredentialRotation(context.Background(), plan)
	if err != nil {
		t.Fatalf("load rotation %s: %v", plan.OperationID, err)
	}
	return resume
}

func covKeysResumeTarget(t *testing.T, resume RotationResume, connectorID string) RotationResumeTarget {
	t.Helper()
	for _, entry := range resume.Targets {
		if entry.Target.ConnectorID == connectorID {
			return entry
		}
	}
	t.Fatalf("resume has no target %s: %+v", connectorID, resume.Targets)
	return RotationResumeTarget{}
}

func covKeysAssertState(t *testing.T, resume RotationResume, connectorID string, want RotationTargetState) RotationResumeTarget {
	t.Helper()
	entry := covKeysResumeTarget(t, resume, connectorID)
	if entry.State != want {
		t.Fatalf("connector %s resume state = %q, want %q", connectorID, entry.State, want)
	}
	return entry
}

func covKeysReadyForInstall(install CredentialRotationInstall, sessionID string, readyAt time.Time) CredentialRotationReady {
	return CredentialRotationReady{
		AccountID: install.AccountID, TunnelID: install.TunnelID, OperationID: install.OperationID,
		ConnectorID: install.ConnectorID, HostID: install.HostID, SessionID: sessionID,
		PreviousSessionID: install.SessionID, ProcessGeneration: install.ReplacementProcessGeneration,
		TargetSetHash: install.TargetSetHash, OldCredentialGeneration: install.OldCredentialGeneration,
		NewCredentialGeneration: install.NewCredentialGeneration, NewIdentityKeyID: install.NewIdentityKeyID,
		NewIdentityKeyThumbprint: install.NewIdentityKeyThumbprint, NewPublicKey: install.NewPublicKey,
		NewCredentialReference: install.NewCredentialReference, NewCredentialValidUntil: install.NewCredentialValidUntil,
		ConfigGeneration: 2, ConfigContentHash: "sha256:" + strings.Repeat("a", 64),
		EdgeReady: true, RouteReady: true, OriginReady: true, ReadyAt: readyAt,
	}
}

func covKeysRevokedAck(revoke CredentialRotationRevoke) CredentialRotationAck {
	return CredentialRotationAck{
		AccountID: revoke.AccountID, TunnelID: revoke.TunnelID, OperationID: revoke.OperationID,
		ConnectorID: revoke.ConnectorID, HostID: revoke.HostID, SessionID: revoke.SessionID,
		ProcessGeneration: revoke.ProcessGeneration, TargetSetHash: revoke.TargetSetHash,
		OldCredentialGeneration: revoke.OldCredentialGeneration, NewCredentialGeneration: revoke.NewCredentialGeneration,
		Status: RotationAckRevoked,
	}
}

// The durable memory store must rebuild every per-target phase (and the aggregate finish time) from
// its recorded transitions, so a restarted coordinator resumes where the durable writes stopped.
func TestCovKeysMemoryRotationLoadReconstructsStatesAtEachPhase(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	oldOne, oldOneID, oldOneThumbprint := rotationKey(81)
	oldTwo, oldTwoID, oldTwoThumbprint := rotationKey(82)
	newOne, _, _ := rotationKey(91)
	newTwo, _, _ := rotationKey(92)
	plan, err := NewRotationPlan("acct_1", "tunnel_1", "op_covkeys_load", []RotationTarget{
		{ConnectorID: "connector_2", HostID: "host_2", OldCredentialGeneration: 8, NewCredentialGeneration: 9},
		{ConnectorID: "connector_1", HostID: "host_1", OldCredentialGeneration: 3, NewCredentialGeneration: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &MemoryRotationPersistence{}
	ctx := context.Background()
	coordinator, err := NewRotationCoordinator(plan, RotationConfig{Store: store, Clock: clock, VerifyOldProof: rotationVerifier(map[string]ed25519.PrivateKey{oldOneID: oldOne, oldTwoID: oldTwo})})
	if err != nil {
		t.Fatal(err)
	}
	if err := coordinator.Start(ctx); err != nil {
		t.Fatal(err)
	}
	resume := covKeysLoadRotation(t, store, plan)
	if !resume.Started || resume.Plan.OperationID != plan.OperationID || resume.Plan.TargetSetHash != plan.TargetSetHash || !resume.FinishedAt.IsZero() || len(resume.Targets) != 2 || resume.Targets[0].Target.ConnectorID != "connector_1" || resume.Targets[1].Target.ConnectorID != "connector_2" {
		t.Fatalf("started resume = %+v", resume)
	}
	covKeysAssertState(t, resume, "connector_1", RotationTargetPending)
	covKeysAssertState(t, resume, "connector_2", RotationTargetPending)

	challengeOne, err := coordinator.Challenge(ctx, "connector_1", "sess_old_1", 7, oldOneID, oldOneThumbprint, "nonce-covkeys-one", now, now.Add(time.Minute), now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	entry := covKeysAssertState(t, resume, "connector_1", RotationTargetChallenged)
	if entry.Challenge.SessionID != "sess_old_1" || !entry.OverlapUntil.Equal(challengeOne.OverlapUntil) || !entry.NewCredentialValidUntil.Equal(challengeOne.NewCredentialValidUntil) {
		t.Fatalf("challenged resume = %+v, challenge %+v", entry, challengeOne)
	}
	covKeysAssertState(t, resume, "connector_2", RotationTargetPending)

	challengeTwo, err := coordinator.Challenge(ctx, "connector_2", "sess_old_2", 4, oldTwoID, oldTwoThumbprint, "nonce-covkeys-two", now, now.Add(time.Minute), now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	proofOne := rotationProofFor(t, challengeOne, oldOne, newOne, "keychain://paperboat/rotation/covkeys_connector_1", now.Add(time.Second))
	installOne, _, err := coordinator.AcceptProof(ctx, proofOne)
	if err != nil {
		t.Fatal(err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	entry = covKeysAssertState(t, resume, "connector_1", RotationTargetInstalled)
	if entry.Proof.ConnectorID != "connector_1" || entry.Install.ConnectorID != "connector_1" || entry.Install.SessionID != "sess_old_1" || entry.Install.NewCredentialReference != "keychain://paperboat/rotation/covkeys_connector_1" {
		t.Fatalf("installed one resume = %+v", entry)
	}
	covKeysAssertState(t, resume, "connector_2", RotationTargetChallenged)

	proofTwo := rotationProofFor(t, challengeTwo, oldTwo, newTwo, "keychain://paperboat/rotation/covkeys_connector_2", now.Add(time.Second))
	if _, _, err := coordinator.AcceptProof(ctx, proofTwo); err != nil {
		t.Fatal(err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	entry = covKeysAssertState(t, resume, "connector_2", RotationTargetInstalled)
	if entry.Proof.ConnectorID != "connector_2" || entry.Install.ConnectorID != "connector_2" || entry.Install.SessionID != "sess_old_2" || entry.Install.NewCredentialReference != "keychain://paperboat/rotation/covkeys_connector_2" {
		t.Fatalf("installed two resume = %+v", entry)
	}

	if _, err := coordinator.MarkReady(ctx, covKeysReadyForInstall(installOne, "sess_new_1", now.Add(2*time.Second))); err != nil {
		t.Fatal(err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	entry = covKeysAssertState(t, resume, "connector_1", RotationTargetReady)
	if entry.Ready.SessionID != "sess_new_1" {
		t.Fatalf("ready one resume = %+v", entry)
	}
	covKeysAssertState(t, resume, "connector_2", RotationTargetInstalled)

	// Rebuild connector two's install from its resume entry to mark it ready, then probe both ready.
	installedTwo := covKeysResumeTarget(t, resume, "connector_2").Install
	if _, err := coordinator.MarkReady(ctx, covKeysReadyForInstall(installedTwo, "sess_new_2", now.Add(2*time.Second))); err != nil {
		t.Fatal(err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	covKeysAssertState(t, resume, "connector_1", RotationTargetReady)
	covKeysAssertState(t, resume, "connector_2", RotationTargetReady)

	revokeOne, err := coordinator.Revoke(ctx, "connector_1")
	if err != nil {
		t.Fatal(err)
	}
	revokeTwo, err := coordinator.Revoke(ctx, "connector_2")
	if err != nil {
		t.Fatal(err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	entry = covKeysAssertState(t, resume, "connector_1", RotationTargetRevoking)
	if entry.Revoke.SessionID != revokeOne.SessionID || entry.Revoke.SessionID != "sess_new_1" {
		t.Fatalf("revoking one resume = %+v, revoke %+v", entry, revokeOne)
	}
	entry = covKeysAssertState(t, resume, "connector_2", RotationTargetRevoking)
	if entry.Revoke.SessionID != revokeTwo.SessionID || entry.Revoke.SessionID != "sess_new_2" || !resume.FinishedAt.IsZero() {
		t.Fatalf("revoking two resume = %+v finished %v", entry, resume.FinishedAt)
	}

	summary, err := coordinator.HandleAck(ctx, covKeysRevokedAck(revokeOne))
	if err != nil || summary.Status != RotationAggregatePending {
		t.Fatalf("first revoked summary=%+v err=%v", summary, err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	covKeysAssertState(t, resume, "connector_1", RotationTargetRevoked)
	covKeysAssertState(t, resume, "connector_2", RotationTargetRevoking)
	if !resume.FinishedAt.IsZero() {
		t.Fatalf("pending aggregate resume finished at %v, want zero", resume.FinishedAt)
	}

	summary, err = coordinator.HandleAck(ctx, covKeysRevokedAck(revokeTwo))
	if err != nil || summary.Status != RotationAggregateSucceeded || !summary.CompletedAt.Equal(now) {
		t.Fatalf("aggregate revoked summary=%+v err=%v", summary, err)
	}
	resume = covKeysLoadRotation(t, store, plan)
	covKeysAssertState(t, resume, "connector_1", RotationTargetRevoked)
	covKeysAssertState(t, resume, "connector_2", RotationTargetRevoked)
	if !resume.FinishedAt.Equal(summary.CompletedAt) {
		t.Fatalf("succeeded resume finished at %v, want %v", resume.FinishedAt, summary.CompletedAt)
	}
}

// A fresh coordinator resuming from the plain memory store must recover the installed and ready
// targets well enough to finish the rotation without reissuing a challenge or losing the installs.
func TestCovKeysMemoryRotationResumeContinuesFromDurableState(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	oldOne, oldOneID, oldOneThumbprint := rotationKey(83)
	oldTwo, oldTwoID, oldTwoThumbprint := rotationKey(84)
	newOne, _, _ := rotationKey(93)
	newTwo, _, _ := rotationKey(94)
	plan, err := NewRotationPlan("acct_1", "tunnel_1", "op_covkeys_resume", []RotationTarget{
		{ConnectorID: "connector_1", HostID: "host_1", OldCredentialGeneration: 3, NewCredentialGeneration: 4},
		{ConnectorID: "connector_2", HostID: "host_2", OldCredentialGeneration: 8, NewCredentialGeneration: 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &MemoryRotationPersistence{}
	ctx := context.Background()
	verifier := rotationVerifier(map[string]ed25519.PrivateKey{oldOneID: oldOne, oldTwoID: oldTwo})
	coordinator, err := NewRotationCoordinator(plan, RotationConfig{Store: store, Clock: clock, VerifyOldProof: verifier})
	if err != nil {
		t.Fatal(err)
	}
	if err := coordinator.Start(ctx); err != nil {
		t.Fatal(err)
	}
	challengeOne, err := coordinator.Challenge(ctx, "connector_1", "sess_old_1", 7, oldOneID, oldOneThumbprint, "nonce-covkeys-resume-1", now, now.Add(time.Minute), now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	challengeTwo, err := coordinator.Challenge(ctx, "connector_2", "sess_old_2", 4, oldTwoID, oldTwoThumbprint, "nonce-covkeys-resume-2", now, now.Add(time.Minute), now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	proofOne := rotationProofFor(t, challengeOne, oldOne, newOne, "keychain://paperboat/rotation/covkeys_resume_1", now.Add(time.Second))
	installOne, _, err := coordinator.AcceptProof(ctx, proofOne)
	if err != nil {
		t.Fatal(err)
	}
	proofTwo := rotationProofFor(t, challengeTwo, oldTwo, newTwo, "keychain://paperboat/rotation/covkeys_resume_2", now.Add(time.Second))
	installTwo, _, err := coordinator.AcceptProof(ctx, proofTwo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.MarkReady(ctx, covKeysReadyForInstall(installOne, "sess_new_1", now.Add(2*time.Second))); err != nil {
		t.Fatal(err)
	}

	resumed, err := NewRotationCoordinator(plan, RotationConfig{Store: store, Clock: clock, VerifyOldProof: verifier})
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.Resume(ctx); err != nil {
		t.Fatalf("resume from memory store: %v", err)
	}
	summary := resumed.Summary()
	if summary.Status != RotationAggregatePending || !summary.CompletedAt.IsZero() || len(summary.Targets) != 2 || summary.Targets[0].Target.ConnectorID != "connector_1" || summary.Targets[0].State != RotationTargetReady || summary.Targets[1].Target.ConnectorID != "connector_2" || summary.Targets[1].State != RotationTargetInstalled {
		t.Fatalf("resumed summary = %+v", summary)
	}
	if _, err := resumed.MarkReady(ctx, covKeysReadyForInstall(installTwo, "sess_new_2", now.Add(2*time.Second))); err != nil {
		t.Fatalf("ready after resume (install not reconstructed): %v", err)
	}
	revokeOne, err := resumed.Revoke(ctx, "connector_1")
	if err != nil {
		t.Fatal(err)
	}
	revokeTwo, err := resumed.Revoke(ctx, "connector_2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resumed.HandleAck(ctx, covKeysRevokedAck(revokeOne)); err != nil {
		t.Fatal(err)
	}
	summary, err = resumed.HandleAck(ctx, covKeysRevokedAck(revokeTwo))
	if err != nil || summary.Status != RotationAggregateSucceeded || !summary.CompletedAt.Equal(now) {
		t.Fatalf("resumed aggregate summary=%+v err=%v", summary, err)
	}

	finished, err := NewRotationCoordinator(plan, RotationConfig{Store: store, Clock: clock, VerifyOldProof: verifier})
	if err != nil {
		t.Fatal(err)
	}
	if err := finished.Resume(ctx); err != nil {
		t.Fatalf("resume finished rotation: %v", err)
	}
	summary = finished.Summary()
	if summary.Status != RotationAggregateSucceeded || !summary.CompletedAt.Equal(now) || len(summary.Targets) != 2 || summary.Targets[0].State != RotationTargetRevoked || summary.Targets[1].State != RotationTargetRevoked {
		t.Fatalf("finished resumed summary = %+v", summary)
	}
}

// Loading an unknown operation, a plan that disagrees with the durable one, or a failing store must
// fail instead of reconstructing another operation's state.
func TestCovKeysMemoryRotationLoadRejectsUnknownTamperedAndFailedStore(t *testing.T) {
	ctx := context.Background()
	plan, err := NewRotationPlan("acct_1", "tunnel_1", "op_covkeys_tamper", []RotationTarget{
		{ConnectorID: "connector_1", HostID: "host_1", OldCredentialGeneration: 3, NewCredentialGeneration: 4},
		{ConnectorID: "connector_2", HostID: "host_2", OldCredentialGeneration: 8, NewCredentialGeneration: 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &MemoryRotationPersistence{}
	if err := store.BeginCredentialRotation(ctx, plan); err != nil {
		t.Fatal(err)
	}
	resume := covKeysLoadRotation(t, store, plan)
	if !resume.Started || len(resume.Targets) != 2 {
		t.Fatalf("control resume = %+v", resume)
	}

	unknown, err := NewRotationPlan("acct_1", "tunnel_1", "op_covkeys_unknown", plan.Targets)
	if err != nil {
		t.Fatal(err)
	}
	retargeted, err := NewRotationPlan("acct_1", "tunnel_1", plan.OperationID, []RotationTarget{
		{ConnectorID: "connector_1", HostID: "host_1", OldCredentialGeneration: 30, NewCredentialGeneration: 31},
		plan.Targets[1],
	})
	if err != nil {
		t.Fatal(err)
	}
	accountPlan := plan
	accountPlan.AccountID = "acct_other"
	tunnelPlan := plan
	tunnelPlan.TunnelID = "tunnel_other"
	hashPlan := plan
	hashPlan.TargetSetHash = "sha256:" + strings.Repeat("a", 64)
	shortPlan := plan
	shortPlan.Targets = plan.Targets[:1]

	for _, test := range []struct {
		name string
		plan RotationPlan
		want error
	}{
		{"unknown operation", unknown, ErrRotationNotFound},
		{"tampered account", accountPlan, ErrContentHashMismatch},
		{"tampered tunnel", tunnelPlan, ErrContentHashMismatch},
		{"tampered target hash", hashPlan, ErrContentHashMismatch},
		{"tampered targets", retargeted, ErrContentHashMismatch},
		{"missing target", shortPlan, ErrContentHashMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			loaded, err := store.LoadCredentialRotation(ctx, test.plan)
			if !errors.Is(err, test.want) {
				t.Fatalf("load err = %v, want %v", err, test.want)
			}
			if loaded.Started || len(loaded.Targets) != 0 {
				t.Fatalf("load returned state %+v alongside %v", loaded, err)
			}
		})
	}

	coordinator, err := NewRotationCoordinator(unknown, RotationConfig{Store: store, Clock: &testClock{now: time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)}, VerifyOldProof: func(context.Context, CredentialRotationProof, []byte, []byte) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := coordinator.Resume(ctx); !errors.Is(err, ErrRotationNotFound) {
		t.Fatalf("resume unknown operation err = %v, want %v", err, ErrRotationNotFound)
	}

	sentinel := errors.New("covkeys persistence unavailable")
	store.Failure = sentinel
	if _, err := store.LoadCredentialRotation(ctx, plan); !errors.Is(err, sentinel) {
		t.Fatalf("load with failing store err = %v, want %v", err, sentinel)
	}
	store.Failure = nil
	covKeysLoadRotation(t, store, plan)
}
