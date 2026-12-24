package selfhost

import (
	"errors"
	"strings"
	"testing"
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

// The usage key of a node whose claim was never finished ends when its install line is cleaned up, and goes on when it is added after all.
func TestTheUsageKeyOfAnUnfinishedClaimEnds(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	node, finished := newServer(t, "eu"), newServer(t, "eu")
	keys := func(node *fakeClaimNode) (id string, valid bool) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT k.key_id,k.revoked_at IS NULL FROM paperboat.control_usage_verification_keys k JOIN paperboat.selfhost_installations i ON i.node_id=k.edge_node_id WHERE i.installation_public_key=$1`, mustPublicKey(node.installationKey())).Scan(&id, &valid); err != nil {
			t.Fatal(err)
		}
		return id, valid
	}
	for id, n := range map[string]*fakeClaimNode{"eu-1": node, "eu-2": finished} {
		_, token := f.token(id)
		if err := f.join(n, token); err != nil {
			t.Fatal(err)
		}
	}
	made, _ := keys(node)
	f.exec(`UPDATE paperboat.selfhost_installations SET claim_complete=false WHERE installation_public_key=$1`, mustPublicKey(node.installationKey()))
	f.token("eu-3")
	if _, valid := keys(node); !valid {
		t.Fatal("the key ended while its install line could still be used")
	}
	f.exec(`UPDATE paperboat.selfhost_join_tokens SET expires_at=now()-interval '2 days' WHERE scope_id=$1 AND installation_public_key IS NOT NULL`, f.owner)
	_, token := f.token("eu-4")
	if _, valid := keys(node); valid {
		t.Fatal("the key of a claim that was never finished is still valid")
	}
	if _, valid := keys(finished); !valid {
		t.Fatal("the key of a node that was added ended")
	}
	if err := f.join(node, token); err != nil {
		t.Fatalf("added after all: %v", err)
	}
	if id, valid := keys(node); !valid || id != made {
		t.Fatalf("added after all, its key is %s (valid %v), was %s", id, valid, made)
	}
}
