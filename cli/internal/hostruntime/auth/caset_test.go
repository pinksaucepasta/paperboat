package auth

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

func testCAKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// The one decision every host makes before it writes a managed-SSH CA set (host child on Linux, macOS and Windows;
// the Windows service before SYSTEM writes): only the server's own, current set for this machine and installation.
func TestVerifiedCASetAcceptsOnlyTheServersCurrentSetForThisMachine(t *testing.T) {
	ca := testCAKey(t)
	revoked := []string{"paperboat:user_a:session_a:m1"}
	good := authtest.CASet("m1", 2, 5, []string{ca}, revoked)
	_, attacker, _ := ed25519.GenerateKey(nil)
	parts := strings.Split(authtest.SignCASet(good), ".")
	stripped := good
	stripped.RevokedKeyIDs = nil
	strippedPayload, _ := json.Marshal(stripped)
	expired := good
	expired.IssuedAt, expired.ExpiresAt = time.Now().Add(-3*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix()
	withExtra := strings.TrimSuffix(string(mustJSON(t, good)), "}") + `,"admin":true}`
	many := good
	for n := range 5000 {
		many.RevokedKeyIDs = append(many.RevokedKeyIDs, fmt.Sprintf("paperboat:user_%d:session_%d:m1", n, n))
	}

	cases := map[string]struct {
		token string
		want  error // nil: accepted
	}{
		"the server's current set":         {authtest.SignCASet(good), nil},
		"5000 revoked key IDs":             {authtest.SignCASet(many), nil},
		"a CA signed by another key":       {authtest.Sign(attacker, authtest.KeyID, wire.CASetType, good), &Error{Code: SignatureInvalid}},
		"a key the JWKS does not have":     {authtest.Sign(attacker, "attacker", wire.CASetType, good), &Error{Code: KeyUnknown}},
		"the revocation list stripped":     {parts[0] + "." + base64.RawURLEncoding.EncodeToString(strippedPayload) + "." + parts[2], &Error{Code: SignatureInvalid}},
		"a replayed older version":         {authtest.SignCASet(authtest.CASet("m1", 2, 3, []string{ca}, nil)), ErrCASetStale},
		"an expired set":                   {authtest.SignCASet(expired), wire.ErrExpired},
		"another machine's set":            {authtest.SignCASet(authtest.CASet("m2", 2, 6, []string{ca}, nil)), ErrCASetWrongMachine},
		"an older installation's set":      {authtest.SignCASet(authtest.CASet("m1", 1, 6, []string{ca}, nil)), ErrCASetWrongMachine},
		"a newer installation (reinstall)": {authtest.SignCASet(authtest.CASet("m1", 3, 5, []string{ca}, nil)), nil},
		"another token type":               {authtest.Sign(authtest.Signer, authtest.KeyID, "paperboat-credential+jwt", good), &Error{Code: AlgorithmInvalid}},
		"an unknown claim":                 {authtest.Sign(authtest.Signer, authtest.KeyID, wire.CASetType, json.RawMessage(withExtra)), &Error{Code: Malformed}},
		"unsigned JSON":                    {string(mustJSON(t, good)), &Error{Code: Malformed}},
		"claims Check refuses (no CA key)": {authtest.SignCASet(authtest.CASet("m1", 2, 6, nil, nil)), wire.ErrInvalidClaims},
		"over the size cap":                {strings.Repeat("a", wire.MaxCASetTokenBytes+1), wire.ErrInvalidClaims},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			claims, err := VerifiedCASet(t.Context(), authtest.NewKeys(), tc.token, CASetRecord{MachineID: "m1", Generation: 2, Version: 4}, time.Now())
			if tc.want == nil {
				if err != nil || claims.MachineID != "m1" || claims.Keys[0] != ca || claims.Version < 5 {
					t.Fatalf("refused: %+v %v", claims, err)
				}
				return
			}
			var code *Error
			if want, ok := tc.want.(*Error); ok {
				if !errors.As(err, &code) || code.Code != want.Code {
					t.Fatalf("err=%v, want code %s", err, want.Code)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
		})
	}
	// Equal to the applied version is the set in force, not a replay.
	if _, err := VerifiedCASet(t.Context(), authtest.NewKeys(), authtest.SignCASet(good), CASetRecord{MachineID: "m1", Generation: 2, Version: 5}, time.Now()); err != nil {
		t.Fatalf("the applied set again: %v", err)
	}
}

// A rotated signing key is fetched once; an unreachable JWKS is a network error the host retries (keeps its last set).
func TestVerifiedCASetFetchesARotatedKeyOnce(t *testing.T) {
	_, rotated, _ := ed25519.GenerateKey(nil)
	token := authtest.Sign(rotated, "rotated", wire.CASetType, authtest.CASet("m1", 2, 1, []string{testCAKey(t)}, nil))
	keys := authtest.NewKeys()
	keys.Pending = map[string]ed25519.PublicKey{"rotated": rotated.Public().(ed25519.PublicKey)}
	keys.RefreshFn = func() error { return &net.OpError{Op: "dial", Err: errors.New("unreachable")} }
	var network net.Error
	if _, err := VerifiedCASet(t.Context(), keys, token, CASetRecord{MachineID: "m1", Generation: 2}, time.Now()); !errors.As(err, &network) {
		t.Fatalf("unreachable JWKS: %v", err)
	}
	keys.RefreshFn = nil
	if _, err := VerifiedCASet(t.Context(), keys, token, CASetRecord{MachineID: "m1", Generation: 2}, time.Now()); err != nil || keys.Refreshes != 2 {
		t.Fatalf("after the fetch: %v refreshes=%d", err, keys.Refreshes)
	}
}

// Without a pinned machine no set is accepted; the pin then moves only with the machine's own newer sets.
func TestCASetRecordAcceptsOnlyThePinnedMachine(t *testing.T) {
	ca := testCAKey(t)
	token := authtest.SignCASet(authtest.CASet("m1", 2, 7, []string{ca}, nil))
	if _, err := VerifiedCASet(t.Context(), authtest.NewKeys(), token, CASetRecord{}, time.Now()); !errors.Is(err, ErrCASetWrongMachine) {
		t.Fatalf("a set with no pinned machine: %v", err)
	}
	bound := CASetRecord{MachineID: "m1", Generation: 2}
	claims, err := VerifiedCASet(t.Context(), authtest.NewKeys(), token, bound, time.Now())
	if err != nil {
		t.Fatalf("the bound machine's first set: %v", err)
	}
	pin, changed := bound.Next(claims)
	if !changed || pin != (CASetRecord{MachineID: "m1", Generation: 2, Version: 7, IssuedAt: claims.IssuedAt}) {
		t.Fatalf("pin %+v", pin)
	}
	if next, changed := pin.Next(claims); changed || next != pin {
		t.Fatal("the same set moved the pin")
	}
	for _, record := range []CASetRecord{bound, pin} {
		if parsed, err := ParseCASetRecord(mustJSON(t, record)); err != nil || parsed != record {
			t.Fatalf("parsed %+v %v", parsed, err)
		}
	}
	for _, damaged := range []string{"seven", `{"machine_id":"m1","version":7}`, `{"generation":2}`} {
		if _, err := ParseCASetRecord([]byte(damaged)); err == nil {
			t.Fatalf("a damaged record was read: %s", damaged)
		}
	}
	if record, err := ParseCASetRecord(nil); err != nil || record != (CASetRecord{}) {
		t.Fatalf("no record: %+v %v", record, err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The Windows service pins the owner account: only its sets pass, for whichever machine the verified set names, and a
// change of machine needs a set issued after the last one applied.
func TestVerifiedCASetWithAnOwnerPin(t *testing.T) {
	ca := testCAKey(t)
	owned := func(owner, machine string, version uint64, issuedAt int64) string {
		claims := authtest.CASet(machine, 1, version, []string{ca}, nil)
		claims.OwnerAccountID, claims.IssuedAt = owner, issuedAt
		return authtest.SignCASet(claims)
	}
	now := time.Now().Unix()
	pin := CASetRecord{OwnerAccountID: "owner"}
	if _, err := VerifiedCASet(t.Context(), authtest.NewKeys(), owned("attacker", "m1", 1, now), pin, time.Now()); !errors.Is(err, ErrCASetWrongOwner) {
		t.Fatalf("another account's set: %v", err)
	}
	if _, err := VerifiedCASet(t.Context(), authtest.NewKeys(), owned("", "m1", 1, now), pin, time.Now()); !errors.Is(err, wire.ErrInvalidClaims) {
		t.Fatalf("a set naming no owner: %v", err)
	}
	claims, err := VerifiedCASet(t.Context(), authtest.NewKeys(), owned("owner", "m1", 3, now), pin, time.Now())
	if err != nil {
		t.Fatalf("the owner's set: %v", err)
	}
	pin, _ = pin.Next(claims)
	if pin != (CASetRecord{OwnerAccountID: "owner", MachineID: "m1", Generation: 1, Version: 3, IssuedAt: now}) {
		t.Fatalf("pin %+v", pin)
	}
	if parsed, err := ParseCASetRecord([]byte(`{"owner_account_id":"owner"}`)); err != nil || parsed.OwnerAccountID != "owner" {
		t.Fatalf("an owner-only record: %+v %v", parsed, err)
	}
}

// L3: under an owner pin, a set for another machine of the same owner (re-pair, re-enrol) replaces the applied one
// only when the server issued it strictly later: an older or same-second set of another machine is a replay.
func TestVerifiedCASetSameOwnerOtherMachineOnlyWhenIssuedStrictlyLater(t *testing.T) {
	ca := testCAKey(t)
	now := time.Now().Unix()
	pin := CASetRecord{OwnerAccountID: "owner", MachineID: "m1", Generation: 4, Version: 9, IssuedAt: now}
	set := func(issuedAt int64) string {
		claims := authtest.CASet("m2", 1, 1, []string{ca}, nil)
		claims.OwnerAccountID, claims.IssuedAt = "owner", issuedAt
		return authtest.SignCASet(claims)
	}
	for name, issuedAt := range map[string]int64{"older": now - 60, "same second": now} {
		if _, err := VerifiedCASet(t.Context(), authtest.NewKeys(), set(issuedAt), pin, time.Now()); !errors.Is(err, ErrCASetStale) {
			t.Fatalf("%s set of another machine: %v", name, err)
		}
	}
	claims, err := VerifiedCASet(t.Context(), authtest.NewKeys(), set(now+1), pin, time.Now())
	if err != nil {
		t.Fatalf("the owner's re-paired machine: %v", err)
	}
	// Its lower generation and version become the floors: they belong to the new machine.
	if next, _ := pin.Next(claims); next != (CASetRecord{OwnerAccountID: "owner", MachineID: "m2", Generation: 1, Version: 1, IssuedAt: now + 1}) {
		t.Fatalf("pin %+v", next)
	}
}
