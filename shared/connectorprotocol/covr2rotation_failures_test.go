package connectorprotocol

import (
	"context"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"
)

// covR2RotationCapturingStore records the ack handed to
// RecordCredentialRotationResult, which MemoryRotationPersistence discards.
type covR2RotationCapturingStore struct {
	*MemoryRotationPersistence
	acks      []CredentialRotationAck
	summaries []RotationSummary
}

func (s *covR2RotationCapturingStore) RecordCredentialRotationResult(ctx context.Context, ack CredentialRotationAck, summary RotationSummary) error {
	s.acks = append(s.acks, ack)
	s.summaries = append(s.summaries, summary)
	return s.MemoryRotationPersistence.RecordCredentialRotationResult(ctx, ack, summary)
}

type covR2RotationSetup struct {
	coordinator *RotationCoordinator
	store       *covR2RotationCapturingStore
	plan        RotationPlan
	challenge   CredentialRotationChallenge
	install     CredentialRotationInstall
	ready       CredentialRotationReady
	revoke      CredentialRotationRevoke
	now         time.Time
}

func (s *covR2RotationSetup) covR2RotationValidReady() CredentialRotationReady {
	install := s.install
	return CredentialRotationReady{
		AccountID: s.plan.AccountID, TunnelID: s.plan.TunnelID, OperationID: s.plan.OperationID,
		ConnectorID: "connector_1", HostID: "host_1", SessionID: "sess_new_cov", PreviousSessionID: install.SessionID,
		ProcessGeneration: install.ReplacementProcessGeneration, TargetSetHash: s.plan.TargetSetHash,
		OldCredentialGeneration: install.OldCredentialGeneration, NewCredentialGeneration: install.NewCredentialGeneration,
		NewIdentityKeyID: install.NewIdentityKeyID, NewIdentityKeyThumbprint: install.NewIdentityKeyThumbprint,
		NewPublicKey: install.NewPublicKey, NewCredentialReference: install.NewCredentialReference,
		NewCredentialValidUntil: install.NewCredentialValidUntil, ConfigGeneration: 2,
		ConfigContentHash: "sha256:" + strings.Repeat("c", 64),
		EdgeReady:         true, RouteReady: true, OriginReady: true, ReadyAt: s.now.Add(2 * time.Second),
	}
}

// covR2RotationSetupTo drives a single-target coordinator (challenge
// session "sess_old_cov" gen 7, replacement session "sess_new_cov" gen 8)
// to the requested phase.
func covR2RotationSetupTo(t *testing.T, want RotationTargetState) *covR2RotationSetup {
	t.Helper()
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	oldPrivate, oldID, oldThumbprint := rotationKey(81)
	newPrivate, _, _ := rotationKey(82)
	plan, err := NewRotationPlan("acct_1", "tunnel_1", "op_covr2_rotation", []RotationTarget{
		{ConnectorID: "connector_1", HostID: "host_1", OldCredentialGeneration: 1, NewCredentialGeneration: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &covR2RotationCapturingStore{MemoryRotationPersistence: &MemoryRotationPersistence{}}
	coordinator, err := NewRotationCoordinator(plan, RotationConfig{
		Store: store, Clock: &testClock{now: now},
		VerifyOldProof: rotationVerifier(map[string]ed25519.PrivateKey{oldID: oldPrivate}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := coordinator.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	setup := &covR2RotationSetup{coordinator: coordinator, store: store, plan: plan, now: now}
	if want == RotationTargetPending {
		return setup
	}
	challenge, err := coordinator.Challenge(context.Background(), "connector_1", "sess_old_cov", 7, oldID, oldThumbprint, "nonce-covr2-rotation", now, now.Add(time.Minute), now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	setup.challenge = challenge
	if want == RotationTargetChallenged {
		return setup
	}
	proof := rotationProofFor(t, challenge, oldPrivate, newPrivate, "keychain://paperboat/rotation/covr2", now.Add(time.Second))
	install, _, err := coordinator.AcceptProof(context.Background(), proof)
	if err != nil {
		t.Fatal(err)
	}
	setup.install = install
	if want == RotationTargetInstalled {
		return setup
	}
	ready := setup.covR2RotationValidReady()
	setup.ready = ready
	if _, err := coordinator.MarkReady(context.Background(), ready); err != nil {
		t.Fatal(err)
	}
	if want == RotationTargetReady {
		return setup
	}
	revoke, err := coordinator.Revoke(context.Background(), "connector_1")
	if err != nil {
		t.Fatal(err)
	}
	setup.revoke = revoke
	return setup
}

func covR2RotationAssertRejectedAck(t *testing.T, ack CredentialRotationAck, ready CredentialRotationReady) {
	t.Helper()
	if ack.Status != RotationAckRejected {
		t.Fatalf("ack status=%q, want %q (ack=%+v)", ack.Status, RotationAckRejected, ack)
	}
	if ack.Code != CodeCredentialRotationNotReady {
		t.Fatalf("ack code=%q, want %q", ack.Code, CodeCredentialRotationNotReady)
	}
	if ack.AccountID != ready.AccountID || ack.TunnelID != ready.TunnelID || ack.OperationID != ready.OperationID ||
		ack.ConnectorID != ready.ConnectorID || ack.HostID != ready.HostID || ack.SessionID != ready.SessionID ||
		ack.ProcessGeneration != ready.ProcessGeneration || ack.TargetSetHash != ready.TargetSetHash ||
		ack.OldCredentialGeneration != ready.OldCredentialGeneration || ack.NewCredentialGeneration != ready.NewCredentialGeneration {
		t.Fatalf("rejected ack does not echo ready identity: ack=%+v ready session=%q gen=%d", ack, ready.SessionID, ready.ProcessGeneration)
	}
	if err := ack.Validate(); err != nil {
		t.Fatalf("rejected ack fails validation: %v (ack=%+v)", err, ack)
	}
}

func TestCovR2RotationMarkReadyInvalidReturnsRejectedAck(t *testing.T) {
	setup := covR2RotationSetupTo(t, RotationTargetInstalled)
	valid := setup.covR2RotationValidReady()

	notReady := valid
	notReady.EdgeReady = false
	ack, err := setup.coordinator.MarkReady(context.Background(), notReady)
	if !errors.Is(err, ErrCredentialRotationNotReady) {
		t.Fatalf("edge-not-ready MarkReady error=%v, want ErrCredentialRotationNotReady", err)
	}
	covR2RotationAssertRejectedAck(t, ack, notReady)
	if len(setup.store.Readiness) != 0 {
		t.Fatalf("invalid ready recorded %d readiness rows, want 0", len(setup.store.Readiness))
	}
	if got := setup.coordinator.Summary().Targets[0].State; got != RotationTargetInstalled {
		t.Fatalf("target state=%q after rejected ready, want %q", got, RotationTargetInstalled)
	}

	stale := valid
	stale.ReadyAt = setup.now.Add(-MaxClockSkew - time.Second)
	ack, err = setup.coordinator.MarkReady(context.Background(), stale)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("stale MarkReady error=%v, want ErrInvalidInput", err)
	}
	covR2RotationAssertRejectedAck(t, ack, stale)
	if len(setup.store.Readiness) != 0 {
		t.Fatalf("stale ready recorded %d readiness rows, want 0", len(setup.store.Readiness))
	}
	if got := setup.coordinator.Summary().Targets[0].State; got != RotationTargetInstalled {
		t.Fatalf("target state=%q after stale ready, want %q", got, RotationTargetInstalled)
	}

	readyAck, err := setup.coordinator.MarkReady(context.Background(), valid)
	if err != nil {
		t.Fatalf("valid MarkReady after rejections error=%v", err)
	}
	if readyAck.Status != RotationAckReady || readyAck.SessionID != valid.SessionID || readyAck.ProcessGeneration != valid.ProcessGeneration {
		t.Fatalf("valid ready ack=%+v, want ready ack for session %q gen %d", readyAck, valid.SessionID, valid.ProcessGeneration)
	}
	if len(setup.store.Readiness) != 1 || setup.store.Readiness[0].SessionID != valid.SessionID {
		t.Fatalf("readiness rows=%+v, want exactly the valid ready", setup.store.Readiness)
	}
	if got := setup.coordinator.Summary().Targets[0].State; got != RotationTargetReady {
		t.Fatalf("target state=%q after valid ready, want %q", got, RotationTargetReady)
	}
}

func TestCovR2RotationFailBindsAckToCurrentPhaseSession(t *testing.T) {
	cases := []struct {
		name        string
		phase       RotationTargetState
		wantSession string
		wantGen     uint64
		rebound     bool
	}{
		{"challenged", RotationTargetChallenged, "sess_old_cov", 7, false},
		{"installed", RotationTargetInstalled, "sess_old_cov", 7, false},
		{"ready", RotationTargetReady, "sess_new_cov", 8, false},
		{"revoking", RotationTargetRevoking, "sess_revoke_cov", 9, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setup := covR2RotationSetupTo(t, tc.phase)
			if tc.rebound {
				// A recovered revoke may be rebound to a newer session
				// (rotation_coordinator.go validateRotationResumeTarget);
				// the fresh Revoke path reuses the ready session, which
				// would hide a ready/revoke branch swap in Fail's ack.
				state := setup.coordinator.targets["connector_1"]
				state.revoke.SessionID = tc.wantSession
				state.revoke.ProcessGeneration = tc.wantGen
			}
			const code = CodeCredentialRotationRejected
			summary, err := setup.coordinator.Fail(context.Background(), "connector_1", code)
			if !errors.Is(err, ErrCredentialRotationFailed) {
				t.Fatalf("Fail error=%v, want ErrCredentialRotationFailed", err)
			}
			if len(setup.store.acks) != 1 {
				t.Fatalf("recorded %d result acks, want 1", len(setup.store.acks))
			}
			ack := setup.store.acks[0]
			if ack.Status != RotationAckFailed || ack.Code != code {
				t.Fatalf("ack status=%q code=%q, want failed/%q (ack=%+v)", ack.Status, ack.Code, code, ack)
			}
			if ack.SessionID != tc.wantSession || ack.ProcessGeneration != tc.wantGen {
				t.Fatalf("ack session=%q gen=%d, want phase session %q gen %d", ack.SessionID, ack.ProcessGeneration, tc.wantSession, tc.wantGen)
			}
			if ack.AccountID != setup.plan.AccountID || ack.TunnelID != setup.plan.TunnelID || ack.OperationID != setup.plan.OperationID ||
				ack.ConnectorID != "connector_1" || ack.HostID != "host_1" || ack.TargetSetHash != setup.plan.TargetSetHash ||
				ack.OldCredentialGeneration != 1 || ack.NewCredentialGeneration != 2 {
				t.Fatalf("ack identity mismatch: %+v", ack)
			}
			if err := ack.Validate(); err != nil {
				t.Fatalf("failure ack fails validation: %v (ack=%+v)", err, ack)
			}
			if summary.Status != RotationAggregateFailed || len(summary.Targets) != 1 ||
				summary.Targets[0].State != RotationTargetFailed || summary.Targets[0].Code != code {
				t.Fatalf("returned summary=%+v, want failed aggregate with code %q", summary, code)
			}
			if len(setup.store.summaries) != 1 || setup.store.summaries[0].Status != RotationAggregateFailed {
				t.Fatalf("recorded summaries=%+v, want exactly the failed aggregate", setup.store.summaries)
			}
		})
	}
}
