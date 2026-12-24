package selfhost

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
	"time"
)

// A node's usage key lasts a year. The node renews it well before that with its own credential; a removed node cannot.
func TestANodeRenewsItsUsageKeyUntilItIsRemoved(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	joined := f.one(`SELECT key_id FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1`, f.edge)
	newKey := func() string {
		t.Helper()
		public, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(public)
	}
	next := newKey()
	check := func(current, next string) *UsageKeyAnswer {
		t.Helper()
		answer, err := f.service.UsageKeyCheck(ctx, f.credentialOfNodes, current, next)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	valid := func() string {
		t.Helper()
		return f.one(`SELECT count(*)::text FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1 AND revoked_at IS NULL`, f.edge)
	}
	if got := check(joined, next); got != nil || valid() != "1" {
		t.Fatalf("a new key was renewed: %+v", got)
	}
	later := time.Now().Add(250 * 24 * time.Hour)
	f.service.now = func() time.Time { return later }
	if got := check(joined, ""); got == nil || !got.Renew {
		t.Fatalf("115 days before its end the key is not due: %+v", got)
	}
	renewed := check(joined, next)
	if renewed == nil || renewed.ID == "" || renewed.ID == joined || renewed.PublicKey != next || valid() != "2" {
		t.Fatalf("renewal: %+v, %s valid keys", renewed, valid())
	}
	if again := check(joined, next); again == nil || *again != *renewed || valid() != "2" {
		t.Fatalf("the same renewal again: %+v, %s valid keys", again, valid())
	}
	if got := check(renewed.ID, ""); got != nil {
		t.Fatalf("the new key is due already: %+v", got)
	}
	if left := f.one(`SELECT (expires_at>$2 AND expires_at<$3)::text FROM paperboat.control_usage_verification_keys WHERE key_id=$1`, renewed.ID, later.Add(364*24*time.Hour), later.Add(366*24*time.Hour)); left != "true" {
		t.Fatal("the new key does not last a year")
	}
	// A key that is due itself is never given more time.
	later = later.Add(250 * 24 * time.Hour)
	if got := check(renewed.ID, next); got == nil || !got.Renew || valid() != "2" {
		t.Fatalf("a key renewed itself: %+v", got)
	}
	for range maxUsageKeys {
		_, _ = f.service.UsageKeyCheck(ctx, f.credentialOfNodes, renewed.ID, newKey())
	}
	if _, err := f.service.UsageKeyCheck(ctx, f.credentialOfNodes, renewed.ID, newKey()); !errors.Is(err, ErrLimit) {
		t.Fatalf("a node made keys without end: %v", err)
	}
	before := valid()

	// A key made while the server's clock was ahead starts in the future: its reports are refused, so it is due.
	later = time.Now()
	if got := check(renewed.ID, ""); got == nil || !got.Renew {
		t.Fatalf("a key that starts in the future is not due: %+v", got)
	}

	// The node is retired between the check and the transaction: the renewal waits for the retirement, and finds the node gone.
	retire, err := f.store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer retire.Rollback()
	if _, err = retire.ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='retired',ready=false WHERE id=$1`, f.edge); err != nil {
		t.Fatal(err)
	}
	refused := make(chan error, 1)
	late := newKey()
	go func() {
		_, err := f.service.UsageKeyCheck(ctx, f.credentialOfNodes, renewed.ID, late)
		refused <- err
	}()
	for end := time.Now().Add(10 * time.Second); f.one(`SELECT count(*)::text FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FOR NO KEY UPDATE OF i,n%'`) == "0"; time.Sleep(10 * time.Millisecond) {
		if len(refused) > 0 || time.Now().After(end) {
			t.Fatal("the renewal does not wait for the retirement")
		}
	}
	if err = retire.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-refused; !errors.Is(err, ErrUnauthorized) || valid() != before {
		t.Fatalf("a node retired meanwhile got a key: %v, %s valid keys", err, valid())
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready' WHERE id=$1`, f.edge)

	if err := f.service.RemoveScoped(ctx, f.bob, f.one(`SELECT id FROM paperboat.selfhost_installations WHERE node_id=$1`, f.edge), false); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.UsageKeyCheck(ctx, f.credentialOfNodes, renewed.ID, newKey()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a removed node renewed its key: %+v, %v", got, err)
	}
	if valid() != "0" {
		t.Fatalf("a removed node has %s valid keys", valid())
	}
}
