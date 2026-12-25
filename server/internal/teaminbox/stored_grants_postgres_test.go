package teaminbox

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

// The server keeps each account's manifest grant and hands it only to that account; the sender alone posts them,
// only to a viewer's current vault key, and only after the frozen metadata names the writer key.
func TestPostgresStoredManifestGrantsOnlyToTheirAccount(t *testing.T) {
	f := newStoredFixture(t)
	third := "stored_third_" + f.team
	keys := map[string][]byte{f.sender: hybridkemtest.Public(3), f.recipient: hybridkemtest.Public(4), third: hybridkemtest.Public(5)}
	f.s.sharingKeys = func(_ context.Context, _ *db.Tx, accounts []string) (map[string][]byte, error) {
		out := map[string][]byte{}
		for _, a := range accounts {
			if k := keys[a]; k != nil {
				out[a] = k
			}
		}
		return out, nil
	}
	r, err := f.create()
	if err != nil {
		t.Fatal(err)
	}
	viewers, err := f.s.StoredViewers(f.ctx, f.sender, r.RequestID)
	if err != nil || len(viewers) != 2 || viewers[0].AccountID != f.sender || viewers[1].AccountID != f.recipient || !bytes.Equal(viewers[1].SharingPublicKey, keys[f.recipient]) {
		t.Fatalf("viewers = %+v, %v", viewers, err)
	}
	if _, err := f.s.StoredViewers(f.ctx, f.recipient, r.RequestID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recipient read the sender's viewer list: %v", err)
	}
	grants := []ManifestGrantInput{
		{AccountID: f.sender, SharingPublicKey: keys[f.sender], Sealed: []byte("sealed-for-sender")},
		{AccountID: f.recipient, SharingPublicKey: keys[f.recipient], Sealed: []byte("sealed-for-recipient")},
	}
	if _, err := f.s.PutManifestGrants(f.ctx, f.sender, r.RequestID, grants); !errors.Is(err, ErrConflict) {
		t.Fatalf("grants accepted before the metadata froze the writer key: %v", err)
	}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, f.metadata()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PutManifestGrants(f.ctx, f.recipient, r.RequestID, grants); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-sender posted grants: %v", err)
	}
	stale := []ManifestGrantInput{{AccountID: f.recipient, SharingPublicKey: hybridkemtest.Public(9), Sealed: []byte("x")}}
	if _, err := f.s.PutManifestGrants(f.ctx, f.sender, r.RequestID, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("grant to a key that is not the viewer's current vault accepted: %v", err)
	}
	outsider := []ManifestGrantInput{{AccountID: third, SharingPublicKey: keys[third], Sealed: []byte("x")}}
	if _, err := f.s.PutManifestGrants(f.ctx, f.sender, r.RequestID, outsider); !errors.Is(err, ErrConflict) {
		t.Fatalf("grant to an account outside the request accepted: %v", err)
	}
	if n, err := f.s.PutManifestGrants(f.ctx, f.sender, r.RequestID, grants); err != nil || n != 2 {
		t.Fatalf("granted %d: %v", n, err)
	}
	for account, want := range map[string]string{f.sender: "sealed-for-sender", f.recipient: "sealed-for-recipient"} {
		got, err := f.s.ManifestGrants(f.ctx, account, []string{r.RequestID, "request_unknown"})
		if err != nil || len(got) != 1 || got[0].RequestID != r.RequestID || string(got[0].Sealed) != want || !bytes.Equal(got[0].WriterPublic, f.writer) {
			t.Fatalf("%s grants = %+v, %v", account, got, err)
		}
	}
	if got, err := f.s.ManifestGrants(f.ctx, third, []string{r.RequestID}); err != nil || len(got) != 0 {
		t.Fatalf("a third account read a grant: %+v, %v", got, err)
	}
	// With the team's SSO sign-in due the recipient gets none; the sender, here the team's owner, still does.
	sso := func(owner string, required bool) {
		t.Helper()
		if _, err := f.db.SQL().ExecContext(f.ctx, `UPDATE paperboat.teams SET owner_account=$2,sso_required=$3,sso_session_seconds=3600 WHERE team_id=$1`, f.team, owner, required); err != nil {
			t.Fatal(err)
		}
	}
	sso(f.sender, true)
	for account, want := range map[string]int{f.sender: 1, f.recipient: 0} {
		if got, err := f.s.ManifestGrants(f.ctx, account, []string{r.RequestID}); err != nil || len(got) != want {
			t.Fatalf("%s reads %d grants with the SSO sign-in due, want %d: %v", account, len(got), want, err)
		}
	}
	sso(f.recipient, false)
	// A late seal (the viewer made a new vault) replaces the earlier grant.
	keys[f.recipient] = hybridkemtest.Public(6)
	late := []ManifestGrantInput{{AccountID: f.recipient, SharingPublicKey: keys[f.recipient], Sealed: []byte("late")}}
	if _, err := f.s.PutManifestGrants(f.ctx, f.sender, r.RequestID, late); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.ManifestGrants(f.ctx, f.recipient, []string{r.RequestID}); err != nil || len(got) != 1 || string(got[0].Sealed) != "late" {
		t.Fatalf("late seal not kept: %+v, %v", got, err)
	}
	if _, err := f.s.ManifestGrants(f.ctx, f.sender, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty lookup accepted: %v", err)
	}
}
