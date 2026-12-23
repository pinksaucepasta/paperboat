package teaminbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/smtpmail"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func inboxTestStore(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run Team Inbox integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

type receiptSink struct {
	mu    sync.Mutex
	calls []ReceiptMessage
	fail  int
	err   error // every answer, when set
}

func (s *receiptSink) SendReceipt(_ context.Context, message ReceiptMessage) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, message)
	if s.err != nil {
		return "", s.err
	}
	if s.fail > 0 {
		s.fail--
		return "", errors.New("test sink unavailable")
	}
	return "test-message-" + message.IdempotencyKey, nil
}

func TestPostgresExactApprovalRevocationAndReceiptDelivery(t *testing.T) {
	store := inboxTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	suffix := fmt.Sprint(time.Now().UnixNano())
	sender, recipient, team := "ti_sender_"+suffix, "ti_recipient_"+suffix, "ti-team-"+suffix
	source, ownDestination, destination := "ti_source_"+suffix, "ti_own_destination_"+suffix, "ti_destination_"+suffix
	for _, account := range []string{sender, recipient} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, account); err != nil {
			t.Fatal(err)
		}
	}
	for _, machine := range []struct{ id, owner string }{{source, sender}, {ownDestination, sender}, {destination, recipient}} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive'])`, machine.id, machine.owner, "env_"+machine.id); err != nil {
			t.Fatal(err)
		}
	}
	authority := teams.NewService(store)
	current, err := authority.Create(ctx, recipient, teams.CreateRequest{OperationID: "create_" + suffix, TeamID: team})
	if err != nil {
		t.Fatal(err)
	}
	// Team file delivery requires the paid workspace entitlement, including after resume.
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES($1,$2,'active',2,now()-interval '1 day',now()+interval '30 days') ON CONFLICT(id) DO UPDATE SET state='active',period_start=EXCLUDED.period_start,period_end=EXCLUDED.period_end`, "team:"+team, team); err != nil {
		t.Fatal(err)
	}
	current, err = authority.Get(ctx, recipient, team)
	if err != nil {
		t.Fatal(err)
	}
	invite, err := authority.Invite(ctx, recipient, team, teams.InviteRequest{OperationID: "invite_" + suffix, ExpectedGeneration: current.Generation, AccountID: sender})
	if err != nil {
		t.Fatal(err)
	}
	current, err = authority.Accept(ctx, sender, invite.InvitationID, teams.AcceptRequest{OperationID: "accept_" + suffix})
	if err != nil {
		t.Fatal(err)
	}
	current, err = authority.Machine(ctx, recipient, team, teams.MachineRequest{OperationID: "share_" + suffix, ExpectedGeneration: current.Generation, MachineID: destination, Action: "share"})
	if err != nil {
		t.Fatal(err)
	}
	current, err = authority.GrantMachine(ctx, recipient, team, teams.MachineGrantRequest{OperationID: "grant_" + suffix, ExpectedGeneration: current.Generation, MachineID: destination, Audience: "selected_member", AccountID: sender, Capabilities: []string{"files"}, Active: true})
	if err != nil {
		t.Fatal(err)
	}

	service, _ := New(store, config.Default().Access.FileTransfer)
	service.ConfigureEncryptionKey("task41-team-smtp-encryption-key")
	smtpConfig, err := service.TeamSMTP(ctx, recipient, team)
	if err != nil || smtpConfig.Generation != 1 || smtpConfig.PasswordStored {
		t.Fatalf("default team SMTP=%+v err=%v", smtpConfig, err)
	}
	smtpConfig, err = service.SetTeamSMTP(ctx, recipient, team, SMTPConfig{Host: "smtp.example.test", Port: 587, Username: "team-user", Password: "team-password-secret", FromAddress: "receipts@example.test", TLSMode: "starttls"}, smtpConfig.Generation)
	if err != nil || !smtpConfig.PasswordStored || smtpConfig.Password != "" {
		t.Fatalf("set team SMTP=%+v err=%v", smtpConfig, err)
	}
	// Without the password again, only what is not the server or its user can change.
	kept := SMTPConfig{Host: "smtp.example.test", Port: 587, Username: "team-user", FromAddress: "mail@example.test", TLSMode: "starttls"}
	for name, change := range map[string]func(*SMTPConfig){
		"host": func(c *SMTPConfig) { c.Host = "smtp.elsewhere.test" }, "port": func(c *SMTPConfig) { c.Port = 465 }, "username": func(c *SMTPConfig) { c.Username = "other" },
	} {
		moved := kept
		change(&moved)
		if _, err = service.SetTeamSMTP(ctx, recipient, team, moved, smtpConfig.Generation); !errors.Is(err, secrets.ErrAddressChanged) {
			t.Errorf("the stored password followed a new %s: %v", name, err)
		}
	}
	if smtpConfig, err = service.SetTeamSMTP(ctx, recipient, team, kept, smtpConfig.Generation); err != nil || smtpConfig.FromAddress != kept.FromAddress {
		t.Fatalf("a new sender address with the stored password=%+v err=%v", smtpConfig, err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, recipient); err != nil {
		t.Fatal(err)
	}
	if _, err = service.TeamSMTP(ctx, recipient, team); !errors.Is(err, ErrForbidden) {
		t.Fatalf("suspended owner read team SMTP err=%v", err)
	}
	if _, err = service.SetTeamSMTP(ctx, recipient, team, SMTPConfig{Host: "smtp.changed.test", Port: 587, Username: "team-user", Password: "team-password-secret", FromAddress: "receipts@example.test", TLSMode: "starttls"}, smtpConfig.Generation); !errors.Is(err, ErrForbidden) {
		t.Fatalf("suspended owner changed team SMTP err=%v", err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team); err != nil {
		t.Fatal(err)
	}
	if _, err = service.TeamSMTP(ctx, recipient, team); err != nil {
		t.Fatalf("resumed owner read team SMTP err=%v", err)
	}
	if _, err = service.TeamSMTP(ctx, sender, team); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member read team SMTP=%v", err)
	}
	var encrypted []byte
	if err = store.SQL().QueryRowContext(ctx, `SELECT password_ciphertext FROM paperboat.team_receipt_smtp WHERE team_id=$1`, team).Scan(&encrypted); err != nil || strings.Contains(string(encrypted), "team-password-secret") {
		t.Fatalf("SMTP password storage err=%v", err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET state='offline',online=false WHERE id=$1`, destination); err != nil {
		t.Fatal(err)
	}
	if offline, createErr := service.Create(ctx, RequestInput{RequestID: "tir_offline_" + suffix, OperationID: "op_offline_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_offline_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)}); !errors.Is(createErr, ErrOffline) || offline.RequestID != "" {
		t.Fatalf("offline request=%+v err=%v", offline, createErr)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, destination); err != nil {
		t.Fatal(err)
	}
	request, err := service.Create(ctx, RequestInput{RequestID: "tir_" + suffix, OperationID: "op_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil || request.Status != "pending" {
		t.Fatalf("create=%+v err=%v", request, err)
	}
	checkConcurrentInboxInventorySnapshot(t, ctx, store, service, recipient, request.RequestID)

	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, decideErr := service.Decide(ctx, recipient, request.RequestID, "approved", request.DecisionGeneration)
			results <- decideErr
		}()
	}
	var successes, conflicts int
	for range 2 {
		if decideErr := <-results; decideErr == nil {
			successes++
		} else if errors.Is(decideErr, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(decideErr)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent decisions successes=%d conflicts=%d", successes, conflicts)
	}
	if _, err = service.Consume(ctx, sender, request.RequestID, strings.Repeat("0", 64)); !errors.Is(err, ErrConflict) {
		t.Fatalf("substitution error=%v", err)
	}
	if _, err = service.Consume(ctx, sender, request.RequestID, request.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Consume(ctx, sender, request.RequestID, request.ManifestDigest); err != nil {
		t.Fatalf("exact resume=%v", err)
	}
	checkTransferProgress(t, ctx, service, sender, recipient, request.RequestID)
	policy, err := service.Policy(ctx, recipient)
	if err != nil || policy.Generation != 1 || policy.Acceptance != "manual" {
		t.Fatalf("default policy=%+v err=%v", policy, err)
	}
	policy, err = service.SetPolicy(ctx, recipient, Policy{Acceptance: "manual", ReceiptEmail: true}, policy.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.SetPolicy(ctx, recipient, Policy{Acceptance: "automatic"}, policy.Generation+1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale policy update=%v", err)
	}
	consumed, err := service.Get(ctx, recipient, request.RequestID)
	if err != nil || consumed.Status != "consumed" {
		t.Fatalf("pre-completion status=%q error=%v", consumed.Status, err)
	}
	completed, err := service.Complete(ctx, recipient, request.RequestID, request.ManifestDigest)
	if err == nil && (completed.TransferState != "done" || completed.CommittedBytes != completed.TotalBytes) { // the receipt is the last progress report
		t.Fatalf("completed request shows progress %q, %d of %d bytes", completed.TransferState, completed.CommittedBytes, completed.TotalBytes)
	}
	if err != nil || completed.Status != "completed" || completed.DecisionGeneration != consumed.DecisionGeneration+1 {
		t.Fatalf("completion response status=%q generation=%d want=%d error=%v", completed.Status, completed.DecisionGeneration, consumed.DecisionGeneration+1, err)
	}
	storedCompletion, err := service.Get(ctx, recipient, request.RequestID)
	if err != nil || storedCompletion.Status != completed.Status || storedCompletion.DecisionGeneration != completed.DecisionGeneration {
		t.Fatalf("completion response differs from stored status/generation: %v", err)
	}
	repeatedCompletion, err := service.Complete(ctx, recipient, request.RequestID, request.ManifestDigest)
	if err != nil || repeatedCompletion.Status != "completed" || repeatedCompletion.DecisionGeneration != completed.DecisionGeneration {
		t.Fatalf("completion retry status=%q generation=%d want=%d error=%v", repeatedCompletion.Status, repeatedCompletion.DecisionGeneration, completed.DecisionGeneration, err)
	}
	sink := &receiptSink{fail: 1}
	service.smtpFactory = func(config SMTPConfig) (ReceiptSender, error) {
		if config.Password != "team-password-secret" || config.Host != "smtp.example.test" {
			t.Fatalf("decrypted SMTP config=%+v", config)
		}
		return sink, nil
	}
	worker, _ := NewReceiptWorker(service, sink, time.Millisecond)
	if err = worker.DeliverOne(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.team_inbox_receipt_outbox SET next_attempt_at=now() WHERE request_id=$1`, request.RequestID); err != nil {
		t.Fatal(err)
	}
	if err = worker.DeliverOne(ctx); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	calls := append([]ReceiptMessage(nil), sink.calls...)
	sink.mu.Unlock()
	if len(calls) != 2 || calls[0].IdempotencyKey != request.RequestID || calls[0].Text != calls[1].Text || strings.Contains(calls[0].Text, request.ManifestDigest) {
		t.Fatalf("unsafe or non-idempotent receipts: %+v", calls)
	}
	status, err := service.Get(ctx, recipient, request.RequestID)
	if err != nil || status.ReceiptNotification != "delivered" {
		t.Fatalf("receipt status=%+v err=%v", status, err)
	}
	// A final no from the mail server is not asked again.
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.team_inbox_receipt_outbox SET status='pending',attempts=0,next_attempt_at=now() WHERE request_id=$1`, request.RequestID); err != nil {
		t.Fatal(err)
	}
	sink.err = receiptDeliveryError{cause: &smtpmail.Error{Step: "recipient", Code: 550, Final: true}}
	if err = worker.DeliverOne(ctx); err != nil {
		t.Fatal(err)
	}
	var receiptState string
	var receiptAttempts int
	if err = store.SQL().QueryRowContext(ctx, `SELECT status,attempts FROM paperboat.team_inbox_receipt_outbox WHERE request_id=$1`, request.RequestID).Scan(&receiptState, &receiptAttempts); err != nil || receiptState != "failed" || receiptAttempts != 5 {
		t.Fatalf("refused receipt: %s after %d attempts, %v", receiptState, receiptAttempts, err)
	}
	if err = service.DeleteTeamSMTP(ctx, recipient, team, smtpConfig.Generation); err != nil {
		t.Fatal(err)
	}
	if senderAfterDelete, senderErr := service.teamSMTPSender(ctx, team); senderErr != nil || senderAfterDelete != nil {
		t.Fatalf("team SMTP removal did not restore fallback: sender=%T err=%v", senderAfterDelete, senderErr)
	}
	// Without any mail server the receipt ends at the first look.
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.team_inbox_receipt_outbox SET status='pending',attempts=0,next_attempt_at=now() WHERE request_id=$1`, request.RequestID); err != nil {
		t.Fatal(err)
	}
	mailOff, _ := NewReceiptWorker(service, nil, time.Millisecond)
	if err = mailOff.DeliverOne(ctx); err != nil {
		t.Fatal(err)
	}
	if err = mailOff.DeliverOne(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a receipt is tried again with mail off: %v", err)
	}

	declined, err := service.Create(ctx, RequestInput{RequestID: "tir_decline_" + suffix, OperationID: "op_decline_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_decline_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Decide(ctx, recipient, declined.RequestID, "declined", declined.DecisionGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Consume(ctx, sender, declined.RequestID, declined.ManifestDigest); !errors.Is(err, ErrDeclined) {
		t.Fatalf("declined consume=%v", err)
	}

	base := time.Now().UTC()
	service.now = func() time.Time { return base }
	expired, err := service.Create(ctx, RequestInput{RequestID: "tir_expire_" + suffix, OperationID: "op_expire_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_expire_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: base.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return base.Add(2 * time.Minute) }
	if _, err = service.Decide(ctx, recipient, expired.RequestID, "approved", expired.DecisionGeneration); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired decision=%v", err)
	}
	service.now = func() time.Time { return time.Now().UTC() }

	// Reading a pending request past its expiry reports it expired and writes nothing.
	stale, err := service.Create(ctx, RequestInput{RequestID: "tir_stale_" + suffix, OperationID: "op_stale_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_stale_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.team_inbox_requests SET expires_at=now()-interval '1 minute' WHERE request_id=$1`, stale.RequestID); err != nil {
		t.Fatal(err)
	}
	if got, err := service.Get(ctx, recipient, stale.RequestID); err != nil || got.Status != "expired" {
		t.Fatalf("Get past expiry = %q, %v", got.Status, err)
	}
	if page, total, err := service.Inventory(ctx, recipient, stale.RequestID, "expired", "", 10, 0); err != nil || total != 1 || len(page.Requests) != 1 || page.Requests[0].Status != "expired" {
		t.Fatalf("Inventory expired filter = %+v total %d, %v", page, total, err)
	}
	if page, total, err := service.Inventory(ctx, recipient, stale.RequestID, "pending", "", 10, 0); err != nil || total != 0 || len(page.Requests) != 0 {
		t.Fatalf("Inventory pending filter shows an expired request: %+v total %d, %v", page, total, err)
	}
	var stored string
	if err = store.SQL().QueryRowContext(ctx, `SELECT status FROM paperboat.team_inbox_requests WHERE request_id=$1`, stale.RequestID).Scan(&stored); err != nil || stored != "pending" {
		t.Fatalf("a read wrote the request: stored status %q, %v", stored, err)
	}

	policy, err = service.SetPolicy(ctx, recipient, Policy{Acceptance: "automatic", ReceiptEmail: false}, policy.Generation)
	if err != nil {
		t.Fatal(err)
	}
	automatic, err := service.Create(ctx, RequestInput{RequestID: "tir_auto_" + suffix, OperationID: "op_auto_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_auto_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil || automatic.Status != "approved" {
		t.Fatalf("automatic=%+v err=%v", automatic, err)
	}
	policy, err = service.SetPolicy(ctx, recipient, Policy{Acceptance: "manual", ReceiptEmail: false}, policy.Generation)
	if err != nil {
		t.Fatal(err)
	}
	automatic, err = service.Get(ctx, recipient, automatic.RequestID)
	if err != nil || automatic.Status != "pending" {
		t.Fatalf("policy change did not invalidate automatic approval: %+v err=%v", automatic, err)
	}
	if _, err = service.Decide(ctx, recipient, automatic.RequestID, "approved", automatic.DecisionGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Consume(ctx, sender, automatic.RequestID, automatic.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Complete(ctx, recipient, automatic.RequestID, automatic.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	var optedOutReceipts int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_inbox_receipt_outbox WHERE request_id=$1`, automatic.RequestID).Scan(&optedOutReceipts); err != nil || optedOutReceipts != 0 {
		t.Fatalf("opt-out receipts=%d err=%v", optedOutReceipts, err)
	}

	second, err := service.Create(ctx, RequestInput{RequestID: "tir_revoked_" + suffix, OperationID: "op_revoked_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_revoked_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	second, err = service.Decide(ctx, recipient, second.RequestID, "approved", second.DecisionGeneration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Consume(ctx, sender, second.RequestID, second.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	current, err = authority.GrantMachine(ctx, recipient, team, teams.MachineGrantRequest{OperationID: "revoke_" + suffix, ExpectedGeneration: current.Generation, MachineID: destination, Audience: "selected_member", AccountID: sender, Capabilities: []string{"files"}, Active: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Consume(ctx, sender, second.RequestID, second.ManifestDigest); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked retry error=%v", err)
	}
	third, err := service.Create(ctx, RequestInput{RequestID: "tir_denied_" + suffix, OperationID: "op_denied_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_denied_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if !errors.Is(err, ErrForbidden) || third.RequestID != "" {
		t.Fatalf("revoked create=%+v err=%v", third, err)
	}

	same, err := service.Create(ctx, RequestInput{RequestID: "tir_same_" + suffix, OperationID: "op_same_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: ownDestination, BatchID: "fb_same_" + suffix, FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil || same.Status != "not_required" {
		t.Fatalf("same-account request=%+v err=%v", same, err)
	}
}

// checkTransferProgress drives the sender's progress reports on a consumed 5-byte request.
func checkTransferProgress(t *testing.T, ctx context.Context, service *Service, sender, recipient, requestID string) {
	t.Helper()
	report := func(account string, p Progress) (Request, error) {
		return service.ReportProgress(ctx, account, requestID, p)
	}
	if _, err := report(recipient, Progress{TransferMode: "automatic", TransferState: "sending", CommittedBytes: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recipient progress: %v", err)
	}
	for _, bad := range []Progress{
		{TransferMode: "automatic", TransferState: "paused", CommittedBytes: 1},
		{TransferMode: "automatic", TransferState: "sending", PauseReason: "no_eligible_path", CommittedBytes: 1},
		{TransferMode: "fast", TransferState: "sending", CommittedBytes: 1},
		{TransferMode: "automatic", TransferState: "sending", CommittedBytes: -1},
	} {
		if _, err := report(sender, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("progress %+v: %v", bad, err)
		}
	}
	got, err := report(sender, Progress{TransferMode: "unlimited", TransferState: "sending", CommittedBytes: 2})
	if err != nil || got.TransferMode != "unlimited" || got.TransferState != "sending" || got.CommittedBytes != 2 || got.TotalBytes != 5 {
		t.Fatalf("sending: %+v %v", got, err)
	}
	got, err = report(sender, Progress{TransferMode: "unlimited", TransferState: "paused", PauseReason: "no_eligible_path", CommittedBytes: 2})
	if err != nil || got.TransferState != "paused" || got.PauseReason != "no_eligible_path" {
		t.Fatalf("paused: %+v %v", got, err)
	}
	for name, bad := range map[string]Progress{
		"bytes go back":  {TransferMode: "unlimited", TransferState: "sending", CommittedBytes: 1},
		"mode changes":   {TransferMode: "automatic", TransferState: "sending", CommittedBytes: 3},
		"past the total": {TransferMode: "unlimited", TransferState: "sending", CommittedBytes: 6},
	} {
		if _, err := report(sender, bad); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	got, err = report(sender, Progress{TransferMode: "unlimited", TransferState: "done", CommittedBytes: 5})
	if err != nil || got.TransferState != "done" || got.PauseReason != "" || got.CommittedBytes != 5 {
		t.Fatalf("done: %+v %v", got, err)
	}
	if again, err := report(sender, Progress{TransferMode: "unlimited", TransferState: "done", CommittedBytes: 5}); err != nil || again.CommittedBytes != 5 {
		t.Fatalf("an unchanged report must answer the current state: %+v %v", again, err)
	}
	page, err := service.List(ctx, recipient)
	if err != nil {
		t.Fatal(err)
	}
	for _, listed := range page.Requests {
		if listed.RequestID == requestID && (listed.TransferMode != "unlimited" || listed.TransferState != "done" || listed.CommittedBytes != 5 || listed.TotalBytes != 5) {
			t.Fatalf("listed progress: %+v", listed)
		}
	}
}
