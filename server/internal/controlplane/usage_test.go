package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

func TestValidateUsageReport(t *testing.T) {
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	valid := usageReport("op_valid_01", "epoch_valid_01", 100, now)
	for name, mutate := range map[string]func(*UsageReport){
		"missing operation": func(r *UsageReport) { r.OperationID = "" },
		"negative bytes":    func(r *UsageReport) { r.Bytes = -1 },
		"bad direction":     func(r *UsageReport) { r.Direction = "sideways" },
		"bad revision":      func(r *UsageReport) { r.RouteRevision = 0 },
		"reversed interval": func(r *UsageReport) { r.IntervalEnd = r.IntervalStart.Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			report := valid
			mutate(&report)
			if err := validateUsageReport(report); !errors.Is(err, ErrInvalidUsageReport) {
				t.Fatalf("error = %v, want ErrInvalidUsageReport", err)
			}
		})
	}
}

func TestReconcileUsageAbsoluteCounters(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)

	report := usageReport("op_usage_1_"+suffix, "epoch_usage_1_"+suffix, 100, now)
	report.EdgeNodeID, report.EnvironmentID, report.RouteID = "node_"+suffix, "env_"+suffix, "route_"+suffix
	first, err := ReconcileUsageWithBandwidth(ctx, store, report, now, nil)
	if err != nil || first.DeltaBytes != 100 || first.Duplicate {
		t.Fatalf("first receipt = %#v, %v", first, err)
	}
	replay, err := ReconcileUsageWithBandwidth(ctx, store, report, now.Add(time.Second), nil)
	if err != nil || replay.DeltaBytes != 0 || !replay.Duplicate {
		t.Fatalf("replay receipt = %#v, %v", replay, err)
	}

	higher := report
	higher.OperationID, higher.Bytes = "op_usage_2_"+suffix, 160
	higher.IntervalStart, higher.IntervalEnd = report.IntervalEnd, report.IntervalEnd.Add(time.Minute)
	receipt, err := ReconcileUsageWithBandwidth(ctx, store, higher, now.Add(time.Minute), nil)
	if err != nil || receipt.DeltaBytes != 60 {
		t.Fatalf("higher receipt = %#v, %v", receipt, err)
	}

	lower := higher
	lower.OperationID, lower.Bytes = "op_usage_3_"+suffix, 120
	lower.IntervalStart, lower.IntervalEnd = higher.IntervalEnd, higher.IntervalEnd.Add(time.Minute)
	receipt, err = ReconcileUsageWithBandwidth(ctx, store, lower, now.Add(2*time.Minute), nil)
	if err != nil || receipt.DeltaBytes != 0 {
		t.Fatalf("lower receipt = %#v, %v", receipt, err)
	}

	reset := lower
	reset.OperationID, reset.CounterEpoch, reset.Bytes = "op_usage_4_"+suffix, "epoch_usage_2_"+suffix, 10
	reset.IntervalStart, reset.IntervalEnd = lower.IntervalEnd, lower.IntervalEnd.Add(time.Minute)
	receipt, err = ReconcileUsageWithBandwidth(ctx, store, reset, now.Add(3*time.Minute), nil)
	if err != nil || receipt.DeltaBytes != 10 {
		t.Fatalf("epoch reset receipt = %#v, %v", receipt, err)
	}
}

func TestReconcileUsageAcceptsEphemeralPeerRelaySubject(t *testing.T) {
	store := openControlPlaneTestDB(t)
	now := time.Date(2026, 8, 6, 21, 0, 0, 0, time.UTC)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)
	report := usageReport("op_peer_usage_"+suffix, "epoch_peer_usage_"+suffix, 128, now)
	report.EdgeNodeID = "node_" + suffix
	report.EnvironmentID = "env_" + suffix
	report.RouteID = "peer_ephemeral_" + suffix
	receipt, err := ReconcileUsageWithBandwidth(context.Background(), store, report, now, nil)
	if err != nil || receipt.DeltaBytes != 128 {
		t.Fatalf("peer relay receipt = %#v, %v", receipt, err)
	}
}

func TestReconcileUsageAcceptsIntervalOnlyRetry(t *testing.T) {
	store := openControlPlaneTestDB(t)
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)
	report := usageReport("op_interval_retry_"+suffix, "epoch_interval_retry_"+suffix, 10, now)
	report.EdgeNodeID, report.EnvironmentID, report.RouteID = "node_"+suffix, "env_"+suffix, "route_"+suffix
	if _, err := ReconcileUsageWithBandwidth(context.Background(), store, report, now, nil); err != nil {
		t.Fatal(err)
	}
	report.IntervalStart = report.IntervalStart.Add(time.Hour)
	report.IntervalEnd = report.IntervalEnd.Add(time.Hour)
	retry, err := ReconcileUsageWithBandwidth(context.Background(), store, report, now.Add(time.Hour), nil)
	if err != nil || !retry.Duplicate || retry.DeltaBytes != 0 {
		t.Fatalf("retry = %#v, %v", retry, err)
	}
}

func TestEdgeUsageRequiresActiveNodeSignature(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyID := "usage_key_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_usage_verification_keys (key_id,edge_node_id,public_key,not_before,expires_at) VALUES ($1,$2,$3,$4,$5)`, keyID, "node_"+suffix, []byte(publicKey), now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	request := edgeUsageRequest{OperationID: "op_signed_" + suffix, Node: "node_" + suffix, Epoch: "epoch_signed_" + suffix, Environment: "env_" + suffix, Route: "route_" + suffix, Revision: 1, Direction: "egress", Bytes: 25, Start: now.Add(-time.Minute), End: now}
	document := signedUsageDocument{OperationID: request.OperationID, Key: signedUsageKey{Node: request.Node, Epoch: request.Epoch, Environment: request.Environment, Route: request.Route, Direction: request.Direction, Revision: request.Revision}, Bytes: request.Bytes, Start: request.Start, End: request.End}
	payload, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(signedUsageEnvelope{Algorithm: "EdDSA", KeyID: keyID, Payload: base64.RawURLEncoding.EncodeToString(payload), Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, payload))})
	if err != nil {
		t.Fatal(err)
	}
	request.Payload = envelope
	service := NewEdgeService(store, "unused-test-credential")
	service.SetClock(func() time.Time { return now })
	// The key before this one ends once this one works, and not before: when the reports it signed can no longer arrive.
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_usage_verification_keys (key_id,edge_node_id,public_key,not_before,expires_at) VALUES ($1,$2,$3,$4,$5)`, keyID+"_before", "node_"+suffix, make([]byte, 32), now.Add(-240*24*time.Hour), now.Add(120*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	endOfOld := func() (end time.Time) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT expires_at FROM paperboat.control_usage_verification_keys WHERE key_id=$1`, keyID+"_before").Scan(&end); err != nil {
			t.Fatal(err)
		}
		return end
	}
	forged := request
	forged.Bytes++
	if _, err := service.Usage(ctx, forged); !errors.Is(err, ErrUsageSignature) || !endOfOld().Equal(now.Add(120*24*time.Hour)) {
		t.Fatalf("a report that was refused ended the old key at %v (%v)", endOfOld(), err)
	}
	receipt, err := service.Usage(ctx, request)
	if err != nil || receipt.DeltaBytes != 25 {
		t.Fatalf("signed usage = %#v, %v", receipt, err)
	}
	if end := endOfOld(); !end.Equal(now.Add(accountingauthority.DeliveryWindow)) {
		t.Fatalf("the old key ends at %v", end)
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_usage_verification_keys SET revoked_at=$2 WHERE key_id=$1`, keyID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Usage(ctx, request); !errors.Is(err, ErrUsageSignature) {
		t.Fatalf("revoked replay error = %v, want ErrUsageSignature", err)
	}
}

func TestReconcileUsageDebitsMachineBandwidthAndKeepsTheEnvironmentAtExhaustion(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)
	userID, machineID := "usage_bw_user_"+suffix, "usage_bw_machine_"+suffix
	cleanupUsageBandwidthScope(t, store, userID, machineID, "ent_"+suffix)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ($1,$2,$3,'machine-test','active',1,100,$4,$5)`, "ent_"+suffix, userID, "sub_"+suffix, now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online) VALUES ($1,$2,$3,'linux','amd64','/home/test','online','occupied',true)`, machineID, userID, "env_"+suffix); err != nil {
		t.Fatal(err)
	}
	debit := usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil)
	report := usageReport("op_bw_"+suffix, "epoch_bw_"+suffix, 120, now)
	report.EdgeNodeID, report.EnvironmentID, report.RouteID = "node_"+suffix, "env_"+suffix, "route_"+suffix
	receipt, err := ReconcileUsageWithBandwidth(ctx, store, report, now, debit)
	if err != nil || receipt.DeltaBytes != 120 {
		t.Fatalf("receipt = %#v, %v", receipt, err)
	}
	replay, err := ReconcileUsageWithBandwidth(ctx, store, report, now.Add(time.Second), debit)
	if err != nil || !replay.Duplicate || replay.DeltaBytes != 0 {
		t.Fatalf("replay = %#v, %v", replay, err)
	}
	var consumed int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT consumed_included_bytes FROM paperboat.user_machine_bandwidth_periods WHERE user_machine_id=$1`, machineID).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if consumed != 100 {
		t.Fatalf("consumed bandwidth = %d, want 100", consumed)
	}
	var desired string
	if err := store.SQL().QueryRowContext(ctx, `SELECT desired_state FROM paperboat.control_environments WHERE id=$1`, "env_"+suffix).Scan(&desired); err != nil {
		t.Fatal(err)
	}
	// At the cap hosted edge traffic is throttled, never refused; the environment itself is not
	// suspended, so direct machine-to-machine access continues.
	if desired != "active" {
		t.Fatalf("environment desired state = %q, want active (exhaustion must not suspend the environment)", desired)
	}
}

func TestReconcileDelayedUsageAfterMachineDisconnect(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	intervalEnd := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	receivedAt := intervalEnd.Add(2 * time.Hour)
	suffix := fmt.Sprintf("delayed_%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)
	userID, machineID := "usage_bw_user_"+suffix, "usage_bw_machine_"+suffix
	cleanupUsageBandwidthScope(t, store, userID, machineID, "ent_"+suffix)
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ($1,$2,$3,'machine-test','active',1,1000,$4,$5)`, "ent_"+suffix, userID, "sub_"+suffix, intervalEnd.Add(-time.Hour), intervalEnd.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online) VALUES ($1,$2,$3,'linux','amd64','/home/test','offline','released',false)`, machineID, userID, "env_"+suffix); err != nil {
		t.Fatal(err)
	}
	debit := usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil)
	report := usageReport("op_bw_"+suffix, "epoch_bw_"+suffix, 125, intervalEnd)
	report.EdgeNodeID, report.EnvironmentID, report.RouteID = "node_"+suffix, "env_"+suffix, "route_"+suffix
	receipt, err := ReconcileUsageWithBandwidth(ctx, store, report, receivedAt, debit)
	if err != nil || receipt.DeltaBytes != 125 {
		t.Fatalf("delayed receipt = %#v, %v", receipt, err)
	}
	var consumed int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT consumed_included_bytes FROM paperboat.user_machine_bandwidth_periods WHERE user_machine_id=$1`, machineID).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if consumed != 125 {
		t.Fatalf("consumed delayed bandwidth = %d, want 125", consumed)
	}
}

func cleanupUsageBandwidthScope(t *testing.T, store *db.DB, userID, machineID, entitlementID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.user_machine_bandwidth_periods WHERE user_machine_id=$1`, machineID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.user_machines WHERE id=$1`, machineID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.user_machine_entitlements WHERE id=$1`, entitlementID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, userID)
	})
}

func usageReport(operationID, epoch string, bytes int64, now time.Time) UsageReport {
	return UsageReport{OperationID: operationID, EdgeNodeID: "node", CounterEpoch: epoch, EnvironmentID: "env", RouteID: "route", RouteRevision: 1, Direction: "ingress", Bytes: bytes, IntervalStart: now.Add(-time.Minute), IntervalEnd: now}
}

// uniqueScope names one run of one test: ids built from it cannot collide with another test's or with an earlier
// iteration's rows under -count=N or a database that outlives the package's first run.
func uniqueScope(t *testing.T) string {
	return strings.ReplaceAll(t.Name(), "/", "_") + "_" + strconv.FormatInt(scopeSeq.Add(1), 36) + strconv.FormatInt(time.Now().UnixNano(), 36)
}

var scopeSeq atomic.Int64

func openControlPlaneTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run control-plane PostgreSQL integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	// Named connections: the storm test samples only its own store's sessions, not the shared database's.
	store, err := db.Open(config.Database{Driver: "postgres", DSN: db.TestDSNWithApplicationName(dsn, fmt.Sprintf("controlplane_test_%d", time.Now().UnixNano()))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

func seedUsageScope(t *testing.T, store *db.DB, suffix string) {
	t.Helper()
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_usage_counters WHERE environment_id=$1`, "env_"+suffix)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_routes WHERE environment_id=$1`, "env_"+suffix)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, "node_"+suffix)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_environments WHERE id=$1`, "env_"+suffix)
	})
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments (id, workspace_id) VALUES ($1,$2)`, "env_"+suffix, "workspace_"+suffix); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_tunnel_nodes (id,edge_pool,protocol_version,process_epoch) VALUES ($1,'default','1.0',$2)`, "node_"+suffix, "process_"+suffix); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_routes (id,environment_id,kind,public_host,target_host,target_port) VALUES ($1,$2,'runtime_https_wss',$3,'127.0.0.1',8443)`, "route_"+suffix, "env_"+suffix, "route-"+suffix+".example.test"); err != nil {
		t.Fatal(err)
	}
}

type countingDebiter struct{ total int64 }

func (d *countingDebiter) DebitEnvironmentBandwidthTx(_ context.Context, _ *db.Tx, _ string, bytes int64, _ time.Time) (int64, bool, error) {
	d.total += bytes
	return bytes, false, nil
}

// An edge that crashes mid-batch resends reports it already delivered, in any order. No resend is
// above its counter, so the counter and the bandwidth debit each count the bytes once.
func TestReconcileUsageResentBatchCountsOnce(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	seedUsageScope(t, store, suffix)
	base := usageReport("op_resend_1_"+suffix, "epoch_resend_"+suffix, 100, now)
	base.EdgeNodeID, base.EnvironmentID, base.RouteID = "node_"+suffix, "env_"+suffix, "route_"+suffix
	higher := base
	higher.OperationID, higher.Bytes = "op_resend_2_"+suffix, 160
	higher.IntervalStart, higher.IntervalEnd = base.IntervalEnd, base.IntervalEnd.Add(time.Minute)
	other := base
	other.OperationID, other.Direction, other.Bytes = "op_resend_3_"+suffix, "egress", 50
	batch := []UsageReport{base, higher, other}
	debiter := &countingDebiter{}
	for _, report := range batch {
		if receipt, err := ReconcileUsageWithBandwidth(ctx, store, report, now.Add(time.Hour), debiter); err != nil || receipt.Duplicate {
			t.Fatalf("first delivery of %s = %#v, %v", report.OperationID, receipt, err)
		}
	}
	for _, report := range []UsageReport{other, base, higher, base} {
		receipt, err := ReconcileUsageWithBandwidth(ctx, store, report, now.Add(2*time.Hour), debiter)
		if err != nil || !receipt.Duplicate {
			t.Fatalf("resend of %s = %#v, %v", report.OperationID, receipt, err)
		}
	}
	var counted int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT COALESCE(sum(bytes),0) FROM paperboat.control_usage_counters WHERE environment_id=$1`, "env_"+suffix).Scan(&counted); err != nil {
		t.Fatal(err)
	}
	if counted != 210 || debiter.total != 210 {
		t.Fatalf("counter bytes=%d debited=%d, want 210, 210", counted, debiter.total)
	}
}

// The same random edge reports (running totals of several counters, resent, late and out of order) are charged as the storage
// with one receipt per report charged them, and the usage history adds up to the same bytes.
func TestReconcileUsageChargesLikeReceiptsDid(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	seed := time.Now().UnixNano()
	random := mathrand.New(mathrand.NewSource(seed))
	suffix := fmt.Sprintf("like_%d", seed)
	seedUsageScope(t, store, suffix)
	now := time.Now().UTC().Truncate(time.Second)
	user := "usage_like_" + suffix
	workspace := "personal:" + user
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM usage_accounting_authorities WHERE workspace_id='personal:'||$1`, `DELETE FROM bandwidth_events WHERE workspace_hash=hashtextextended('personal:'||$1,0)`,
			`DELETE FROM billing_workspace_usage_periods WHERE workspace_id='personal:'||$1`, `DELETE FROM billing_workspaces WHERE user_id=$1`, `DELETE FROM users WHERE id=$1`} {
			if _, err := store.SQL().ExecContext(ctx, query, user); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	const old = accountingauthority.DeliveryWindow + time.Hour // delivered too late to be billed
	binding := accountingauthority.Binding{ID: "grant:" + suffix, Node: "node_" + suffix, Environment: "env_" + suffix, Route: "route_" + suffix, Revision: 1, User: user, IssuedAt: now.Add(-old - time.Hour), ExpiresAt: now.Add(time.Minute)}
	exec(`INSERT INTO billing_workspaces(id,user_id) VALUES($1,$2)`, workspace, user)
	exec(`INSERT INTO billing_workspace_usage_periods(workspace_id,period_start,period_end,included_bytes) VALUES($1,$2,$3,NULL)`, workspace, now.Add(-old-2*time.Hour), now.Add(time.Hour))
	if err := accountingauthority.Record(ctx, store, binding, scopedTestQuota{}); err != nil {
		t.Fatal(err)
	}
	totals := map[string]int64{}
	var sent []UsageReport
	receipts, counters := map[string]bool{}, map[string]int64{}
	var charged, history int64
	for n := 0; n < 600; n++ {
		var report UsageReport
		if len(sent) > 0 && random.Intn(3) == 0 {
			report = sent[random.Intn(len(sent))] // a resend, or one that arrives after later ones
		} else {
			key := fmt.Sprintf("%s/%s", []string{"ingress", "egress"}[random.Intn(2)], []string{"e1", "e2", "e3"}[random.Intn(3)])
			totals[key] += int64(random.Intn(5000))
			direction, epoch, _ := strings.Cut(key, "/")
			end := now.Add(-time.Duration(random.Intn(3600)) * time.Second)
			if random.Intn(6) == 0 {
				end = end.Add(-old)
			}
			// The edge's operation id is a digest of the counter and its value (edge/internal/usage/meter.go).
			report = UsageReport{AuthorityID: binding.ID, OperationID: fmt.Sprintf("usage_%s_%s_%d", suffix, key, totals[key]), EdgeNodeID: binding.Node, CounterEpoch: epoch, EnvironmentID: binding.Environment,
				RouteID: binding.Route, RouteRevision: 1, Direction: direction, Bytes: totals[key], IntervalStart: end.Add(-time.Minute), IntervalEnd: end}
			if random.Intn(5) == 0 {
				sent = append(sent, report) // delivered later, if at all
				continue
			}
			sent = append(sent, report)
		}
		// With receipts: a known operation is a duplicate, any other adds what is above its counter.
		key, want := report.Direction+"/"+report.CounterEpoch, int64(0)
		if !receipts[report.OperationID] {
			receipts[report.OperationID] = true
			want = max(report.Bytes-counters[key], 0)
			counters[key] = max(counters[key], report.Bytes)
		}
		got, err := ReconcileScopedUsage(ctx, store, report, now, scopedTestDebiter{})
		if err != nil || got.DeltaBytes != want {
			t.Fatalf("seed %d, report %d: %+v %v, want %d new bytes", seed, n, got, err, want)
		}
		history += want
		if now.Sub(report.IntervalEnd) <= accountingauthority.DeliveryWindow {
			charged += want
		}
	}
	var gotCharged, gotHistory int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT consumed_bytes FROM billing_workspace_usage_periods WHERE workspace_id=$1),(SELECT sum(upload_bytes+download_bytes)::bigint FROM bandwidth_hourly WHERE workspace_hash=hashtextextended($1,0) AND is_day)`, workspace).Scan(&gotCharged, &gotHistory); err != nil {
		t.Fatal(err)
	}
	if gotCharged != charged || gotHistory != history || charged == history {
		t.Fatalf("seed %d: charged %d, history %d; with receipts %d and %d", seed, gotCharged, gotHistory, charged, history)
	}
}
