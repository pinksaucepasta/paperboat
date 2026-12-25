package selfhost

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A node an operator retired is refused with its old credential, and when it joins again the owner is told what to do: a node that
// is retired never starts again, whether it is a tunnel node or only a relay.
func TestARetiredNodeIsRefused(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	line := func(node *fakeClaimNode, id string) error { // an install line, which always adds both roles
		_, token := f.token(id)
		return f.join(node, token)
	}
	code := func(node *fakeClaimNode, _ string) error { // the claim code of a machine that was set up by hand
		_, err := f.enroll(node)
		return err
	}
	for _, c := range []struct {
		id   string
		node *fakeClaimNode
		add  func(*fakeClaimNode, string) error
	}{{"relay-only", newFakeClaimNode(t, "relay", fakeRelay("eu")), code}, {"both", newServer(t, "eu"), line}} {
		node := c.node
		if err := c.add(node, c.id); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		var id string
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT node_id FROM paperboat.selfhost_installations WHERE installation_public_key=$1 ORDER BY capability DESC LIMIT 1`, mustPublicKey(node.installationKey())).Scan(&id); err != nil {
			t.Fatal(err)
		}
		credential, err := f.service.RuntimeCredential(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.service.UpdateCheck(t.Context(), credential, nil); err != nil {
			t.Fatalf("%s: check-in: %v", c.id, err)
		}
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='retired',ready=false WHERE id=$1`, id)
		if _, err = f.service.UpdateCheck(t.Context(), credential, nil); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%s: check-in of a retired node: %v", c.id, err)
		}
		if err = f.service.UpdateReport(t.Context(), credential, "upd", "downloading", "", ""); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%s: update report of a retired node: %v", c.id, err)
		}
		if err = f.service.ReportPorts(t.Context(), credential, ReportedPorts{}); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%s: port report of a retired node: %v", c.id, err)
		}
		if err = c.add(node, c.id+"-again"); !errors.Is(err, ErrRevoked) && (err == nil || !strings.Contains(err.Error(), "pbh uninstall --remove-data")) {
			t.Fatalf("%s: a retired node joined again: %v", c.id, err)
		}
	}
}

// untilItWaits returns once a statement waits for the locks on a node's two rows; done says that it did not.
func (f *drainFixture) untilItWaits(done <-chan error) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waits bool
		if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FOR NO KEY UPDATE OF i,n%')`).Scan(&waits); err != nil {
			f.t.Fatal(err)
		}
		if waits {
			return
		}
		if len(done) > 0 || time.Now().After(end) {
			f.t.Fatal("it does not wait for the retirement")
		}
	}
}

// A node is retired while its machine joins again: the join waits, and finds the node gone.
func TestANodeRetiredWhileItJoinsAgainIsRefused(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	node := newServer(t, "eu")
	_, token := f.token("eu-1")
	if err := f.join(node, token); err != nil {
		t.Fatal(err)
	}
	_, token = f.token("eu-2")
	key := []byte(mustPublicKey(node.installationKey()))
	const nodes = ` IN (SELECT node_id FROM paperboat.selfhost_installations WHERE installation_public_key=$1)`
	retire, err := f.store.SQL().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer retire.Rollback()
	for _, query := range []string{`UPDATE paperboat.control_tunnel_nodes SET state='retired',ready=false WHERE id` + nodes, `UPDATE paperboat.control_usage_verification_keys SET revoked_at=now() WHERE edge_node_id` + nodes} {
		if _, err = retire.ExecContext(t.Context(), query, key); err != nil {
			t.Fatal(err)
		}
	}
	joined := make(chan error, 1)
	go func() { joined <- f.join(node, token) }()
	f.untilItWaits(joined)
	if err = retire.Commit(); err != nil {
		t.Fatal(err)
	}
	wantJoinError(t, <-joined, "join_refused")
	var valid int
	if err = f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.control_usage_verification_keys WHERE revoked_at IS NULL AND edge_node_id`+nodes, key).Scan(&valid); err != nil || valid != 0 {
		t.Fatalf("the retired node has %d usage keys: %v", valid, err)
	}
}

// The usage key of a node that is being added lasts as long as the try; with the finished claim it gets its year.
func TestTheUsageKeyLastsAYearOnceTheClaimIsFinished(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	node := newServer(t, "eu")
	key := func() (id string, left time.Duration) {
		t.Helper()
		var expires time.Time
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT k.key_id,k.expires_at FROM paperboat.control_usage_verification_keys k JOIN paperboat.selfhost_installations i ON i.node_id=k.edge_node_id WHERE i.installation_public_key=$1`, []byte(mustPublicKey(node.installationKey()))).Scan(&id, &expires); err != nil {
			t.Fatal(err)
		}
		return id, time.Until(expires)
	}
	_, token := f.token("eu-1")
	documents := f.service.TrustDocuments
	f.service.TrustDocuments = func(context.Context) ([]byte, []byte, error) { return nil, nil, errors.New("not now") }
	if err := f.join(node, token); err == nil {
		t.Fatal("the claim was finished")
	}
	made, left := key()
	if left > claimWindow {
		t.Fatalf("the key of an unfinished claim lasts %v", left)
	}
	f.exec(`UPDATE paperboat.control_usage_verification_keys SET not_before=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE key_id=$1`, made)
	f.service.TrustDocuments = documents
	if err := f.join(node, token); err != nil {
		t.Fatalf("the next try: %v", err)
	}
	if id, left := key(); id != made || left < usageKeyLifetime-time.Hour {
		t.Fatalf("a finished claim has the key %s for %v, was %s", id, left, made)
	}
}
