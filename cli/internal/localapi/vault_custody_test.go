//go:build darwin || linux

package localapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol/vaultprotocoltest"
)

// sealVaultForTest inlines the deleted env.SealPasswordVault: parse the payload keys, build the protection for
// this head (the credential binds issuer/account/generation), and seal.
func sealVaultForTest(t *testing.T, head env.VaultHead, previous env.DocumentID, password, payload []byte) ([]byte, env.VaultHead) {
	t.Helper()
	keys, err := env.ParseVaultKeys(payload)
	if err != nil {
		t.Fatal(err)
	}
	defer keys.Clear()
	protection, err := env.NewVaultProtection(context.Background(), head, password, nil, keys.WriterSeed)
	if err != nil {
		t.Fatal(err)
	}
	sealed, head, err := env.SealProtectedVault(context.Background(), head, previous, protection, payload)
	if err != nil {
		t.Fatal(err)
	}
	return sealed, head
}

func vaultCustodyFixture(t *testing.T) (string, []byte) {
	t.Helper()
	return vaultCustodyFixtureFor(t, "account_1")
}
func vaultCustodyFixtureFor(t *testing.T, account string) (string, []byte) {
	t.Helper()
	keys, err := env.NewVaultKeys()
	if err != nil {
		t.Fatal(err)
	}
	defer keys.Clear()
	payload, err := keys.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(payload)
	head := env.VaultHead{Issuer: "https://api.example.test", AccountID: account, Generation: 1}
	raw, head := sealVaultForTest(t, head, env.DocumentID{}, []byte("test-password"), payload)
	next, nextHead := sealVaultForTest(t, env.VaultHead{Issuer: head.Issuer, AccountID: head.AccountID, Generation: 2}, head.ID, []byte("test-password"), payload)
	record := config.PasswordVaultRecord{Head: head, Envelope: raw, Payload: payload, Pending: &config.PasswordVaultPending{Head: nextHead, Envelope: next, Payload: payload}, Operation: &config.VaultOperation{WorkspaceID: "personal", Kind: "scope-put", OwnerKind: "personal", OwnerID: head.AccountID, Request: json.RawMessage(`{"encrypted":"opaque-fixture"}`)}}
	encoded, err := json.Marshal(struct {
		Version int `json:"version"`
		config.PasswordVaultRecord
	}{1, record})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(head.Issuer + "\x00" + head.AccountID + "\x00password_vault"))
	t.Cleanup(func() { clear(encoded); clear(raw); clear(next) })
	return vaultCustodyReferencePrefix + hex.EncodeToString(digest[:16]), encoded
}
func decodedCustody(t *testing.T, raw []byte) config.PasswordVaultRecord {
	t.Helper()
	var record struct {
		Version int `json:"version"`
		config.PasswordVaultRecord
	}
	if json.Unmarshal(raw, &record) != nil || record.Version != 1 {
		t.Fatal("invalid custody response")
	}
	return record.PasswordVaultRecord
}
func mustCustody(t *testing.T, client *Client, request VaultCustodyRequest) VaultCustodyResponse {
	t.Helper()
	out, err := client.VaultCustody(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clear(out.Value) })
	return out
}
func startVaultCustodySocket(t *testing.T, store *VaultCustodyStore) *Client {
	t.Helper()
	root := localAPITestDir(t)
	socket := filepath.Join(root, "vault.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), VaultCustody: store})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("custody socket did not stop")
		}
		store.Close()
	})
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.http.CloseIdleConnections)
	return client
}
func TestVaultCustodyAuthenticatedSocketSequentialClientsAndLockFence(t *testing.T) {
	ref, raw := vaultCustodyFixture(t)
	store := NewVaultCustodyStore()
	first := startVaultCustodySocket(t, store)
	second, err := NewClient(first.socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer second.http.CloseIdleConnections()
	request := VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_1"}
	empty := mustCustody(t, first, request)
	if len(empty.Value) != 0 || empty.Generation == 0 {
		t.Fatal("fresh daemon contained custody")
	}
	begin := mustCustody(t, first, VaultCustodyRequest{Reference: ref, Operation: "begin", SessionID: request.SessionID})
	saved := mustCustody(t, first, VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: begin.Generation, Lease: begin.Lease, Value: raw, Unlock: true})
	if saved.ExpiresAt.IsZero() || saved.ExpiresAt.After(time.Now().Add(VaultCustodyLifetime)) {
		t.Fatal("unlock did not establish bounded lifetime")
	}
	mustCustody(t, first, VaultCustodyRequest{Reference: ref, Operation: "end", SessionID: request.SessionID, Lease: begin.Lease})
	read := mustCustody(t, second, request)
	record := decodedCustody(t, read.Value)
	defer record.Clear()
	if len(record.Payload) == 0 || record.Pending == nil || len(record.Pending.Payload) == 0 || read.Lease != "" || !read.ExpiresAt.Equal(saved.ExpiresAt) {
		t.Fatal("second client did not receive same unlocked custody")
	}
	edit := mustCustody(t, second, VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: read.Generation, Value: raw})
	if !edit.ExpiresAt.Equal(saved.ExpiresAt) {
		t.Fatal("ordinary save extended unlock lifetime")
	}
	stale := VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: read.Generation, Value: raw}
	if _, err := first.VaultCustody(context.Background(), stale); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatalf("old generation error=%v", err)
	}
	held := mustCustody(t, second, VaultCustodyRequest{Reference: ref, Operation: "begin", SessionID: request.SessionID})
	locked := mustCustody(t, first, VaultCustodyRequest{Reference: ref, Operation: "lock", SessionID: request.SessionID})
	stale.Generation = held.Generation
	stale.Lease = held.Lease
	if _, err := second.VaultCustody(context.Background(), stale); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatalf("held save crossed explicit lock: %v", err)
	}
	lockedRead := mustCustody(t, first, request)
	lockedRecord := decodedCustody(t, lockedRead.Value)
	defer lockedRecord.Clear()
	if len(lockedRecord.Payload) != 0 || len(lockedRecord.Pending.Payload) != 0 || lockedRecord.Operation == nil || len(lockedRecord.Envelope) == 0 || len(lockedRecord.Pending.Envelope) == 0 || lockedRead.Generation != locked.Generation || !lockedRead.ExpiresAt.IsZero() {
		t.Fatal("lock did not retain only encrypted/reconciliation state")
	}
	stale.Generation = lockedRead.Generation
	stale.Lease = ""
	if _, err := second.VaultCustody(context.Background(), stale); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatalf("ordinary save resurrected locked keys: %v", err)
	}
	wrongRef := VaultCustodyRequest{Reference: vaultCustodyReferencePrefix + strings.Repeat("a", 32), Operation: "get", SessionID: request.SessionID}
	other := mustCustody(t, first, wrongRef)
	wrongRef.Operation = "put"
	wrongRef.Generation = other.Generation
	wrongRef.Value = raw
	wrongRef.Unlock = true
	if _, err := first.VaultCustody(context.Background(), wrongRef); err == nil {
		t.Fatal("record accepted under unrelated issuer/account reference")
	}
	unlocked := mustCustody(t, first, VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: lockedRead.Generation, Value: raw, Unlock: true})
	switched := mustCustody(t, second, VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_2"})
	if len(switched.Value) != 0 || switched.Generation <= unlocked.Generation {
		t.Fatal("session change retained old custody")
	}
	if _, err := first.VaultCustody(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: switched.Generation, Value: raw, Unlock: true}); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatal("old session changed current session custody")
	}
}
func TestVaultCustodyTimerErasesKeysAndShutdownDropsAllState(t *testing.T) {
	ref, raw := vaultCustodyFixture(t)
	store := newVaultCustodyStore(40*time.Millisecond, time.Second)
	defer store.Close()
	request := VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_1"}
	initial, err := store.Handle(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	unlocked, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: initial.Generation, Value: raw, Unlock: true})
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	entry := store.entries[ref]
	heldPayload, heldPending := entry.record.Payload, entry.record.Pending.Payload
	store.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for {
		store.mu.Lock()
		erased := len(entry.record.Payload) == 0 && len(entry.record.Pending.Payload) == 0 && entry.generation > unlocked.Generation
		zeroed := bytes.Equal(heldPayload, make([]byte, len(heldPayload))) && bytes.Equal(heldPending, make([]byte, len(heldPending)))
		store.mu.Unlock()
		if erased {
			if !zeroed {
				t.Fatal("timer detached keys without zeroing owned buffers")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("keys did not expire without a client request")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: unlocked.Generation, Value: raw}); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatal("save crossed timer expiry")
	}
	current, err := store.Handle(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	clear(current.Value)
	if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: current.Generation, Value: raw}); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatal("ordinary current-generation save resurrected expired keys")
	}
	if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: current.Generation, Value: raw, Unlock: true}); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	envelope := store.entries[ref].record.Envelope
	store.mu.Unlock()
	store.Close()
	if !bytes.Equal(envelope, make([]byte, len(envelope))) {
		t.Fatal("shutdown retained envelope buffers")
	}
	if _, err := store.Handle(context.Background(), request); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatal("closed daemon returned custody")
	}
	// An initialization which read missing custody before a daemon restart
	// must not recreate it afterward, even without a mutation lease.
	oldDaemon := NewVaultCustodyStore()
	oldMissing, err := oldDaemon.Handle(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	oldDaemon.Close()
	fresh := NewVaultCustodyStore()
	defer fresh.Close()
	empty, err := fresh.Handle(context.Background(), request)
	if err != nil || len(empty.Value) != 0 {
		t.Fatal("restarted daemon retained custody")
	}
	if _, err := fresh.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: request.SessionID, Generation: oldMissing.Generation, Value: raw, Unlock: true}); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatal("pre-restart initialization resurrected daemon custody")
	}

}

// The new key of the largest team crosses the daemon's socket and comes back, beside another account's unlocked vault.
// The size of the largest team's change is proven where the shared limit is (config, TestPasswordVaultCustodyHoldsTheNewKeyOfTheLargestTeam).
// Here the keys of a tenth of the members go over the socket: far above every usual body, and quick under the race detector.
func TestVaultCustodyCarriesTheNewKeyOfALargeTeam(t *testing.T) {
	change := vaultprotocoltest.LargestTeamRotate(vaultprotocol.MaximumTeamMembers / 10)
	change.Records.Envelopes, change.Records.DocumentIDs = nil, nil
	request, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	otherRef, other := vaultCustodyFixtureFor(t, "account_2")
	ref, small := vaultCustodyFixture(t)
	record := decodedCustody(t, small)
	defer record.Clear()
	record.Operation = &config.VaultOperation{WorkspaceID: "team_1", Kind: "team-rotate", OwnerKind: "team", OwnerID: "team_1", Request: request}
	raw, err := json.Marshal(struct {
		Version int `json:"version"`
		config.PasswordVaultRecord
	}{1, record})
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(startVaultCustodySocket(t, NewVaultCustodyStore()).socket, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer client.http.CloseIdleConnections()
	for reference, value := range map[string][]byte{otherRef: other, ref: raw} {
		begin := mustCustody(t, client, VaultCustodyRequest{Reference: reference, Operation: "begin", SessionID: "session_1"})
		mustCustody(t, client, VaultCustodyRequest{Reference: reference, Operation: "put", SessionID: "session_1", Generation: begin.Generation, Lease: begin.Lease, Value: value, Unlock: true})
	}
	if read := mustCustody(t, client, VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_1"}); !bytes.Equal(read.Value, raw) {
		t.Fatal("the daemon changed the pending key change")
	}
}

func TestVaultCustodyLeaseRenewal(t *testing.T) {
	store := newVaultCustodyStore(time.Hour, time.Hour)
	defer store.Close()
	request := VaultCustodyRequest{Reference: vaultCustodyReferencePrefix + strings.Repeat("a", 32), Operation: "begin", SessionID: "session_1"}
	begin, err := store.Handle(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	entry := store.entries[request.Reference]
	entry.leaseExpires = time.Now().Add(time.Minute)
	store.mu.Unlock()
	request.Operation = "renew"
	if _, err := store.Handle(context.Background(), request); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatalf("renewal without the lease: %v", err)
	}
	request.Lease = begin.Lease
	renewed, err := store.Handle(context.Background(), request)
	if err != nil || renewed.Lease != begin.Lease || renewed.Generation != begin.Generation {
		t.Fatalf("renewal changed the lease: %v", err)
	}
	store.mu.Lock()
	extended := time.Until(entry.leaseExpires) > 30*time.Minute
	store.mu.Unlock()
	if !extended {
		t.Fatal("renewal did not extend the lease")
	}
}
func TestVaultCustodyLeaseCancellationExpiryAndBounds(t *testing.T) {
	store := newVaultCustodyStore(time.Second, 40*time.Millisecond)
	defer store.Close()
	ref := vaultCustodyReferencePrefix + strings.Repeat("a", 32)
	begin, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "begin", SessionID: "session_1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Handle(ctx, VaultCustodyRequest{Reference: ref, Operation: "begin", SessionID: "session_1"}); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled lease waiter succeeded")
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	next, err := store.Handle(ctx, VaultCustodyRequest{Reference: ref, Operation: "begin", SessionID: "session_1"})
	if err != nil || next.Lease == begin.Lease || next.Generation <= begin.Generation {
		t.Fatal("abandoned lease did not expire and fence")
	}
	if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "end", SessionID: "session_1", Lease: begin.Lease}); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatal("old lease released current transaction")
	}
	for _, suffix := range []string{"b", "c", "d"} {
		if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: vaultCustodyReferencePrefix + strings.Repeat(suffix, 32), Operation: "get", SessionID: "session_1"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: vaultCustodyReferencePrefix + strings.Repeat("e", 32), Operation: "get", SessionID: "session_1"}); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	held := len(store.entries)
	store.mu.Unlock()
	if held > vaultCustodyMaximumEntries {
		t.Fatal("unbounded custody reference allocation")
	}
	oversized := make([]byte, vaultCustodyMaximumValueBytes+1)
	if _, err := store.Handle(context.Background(), VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: "session_1", Value: oversized}); !errors.Is(err, ErrVaultCustodyInvalid) {
		t.Fatal("oversized request accepted")
	}
}

// Only unlocked vaults use up the room: the fifth vault gets the room of the one locked longest, whose keys and record are
// wiped and never come back.
func TestVaultCustodyExpiredVaultsMakeRoom(t *testing.T) {
	store := newVaultCustodyStore(time.Hour, time.Hour)
	defer store.Close()
	handle := func(request VaultCustodyRequest) (VaultCustodyResponse, error) {
		request.SessionID = "session_1"
		return store.Handle(context.Background(), request)
	}
	unlock := func(ref string, raw []byte) VaultCustodyResponse {
		t.Helper()
		missing, err := handle(VaultCustodyRequest{Reference: ref, Operation: "get"})
		if err != nil {
			t.Fatal(err)
		}
		unlocked, err := handle(VaultCustodyRequest{Reference: ref, Operation: "put", Generation: missing.Generation, Value: raw, Unlock: true})
		if err != nil {
			t.Fatal(err)
		}
		return unlocked
	}
	var refs [vaultCustodyMaximumEntries + 1]string
	var raws [vaultCustodyMaximumEntries + 1][]byte
	for i := range refs {
		refs[i], raws[i] = vaultCustodyFixtureFor(t, fmt.Sprintf("account_%d", i+1))
	}
	last := len(refs) - 1
	first := unlock(refs[0], raws[0])
	for i := 1; i < last; i++ {
		unlock(refs[i], raws[i])
	}
	if _, err := handle(VaultCustodyRequest{Reference: refs[last], Operation: "get"}); !errors.Is(err, ErrVaultCustodyLimit) {
		t.Fatalf("a vault beyond the unlocked ones: %v", err)
	}
	store.mu.Lock()
	payload, envelope := store.entries[refs[0]].record.Payload, store.entries[refs[0]].record.Envelope
	for _, ref := range refs[:last] {
		store.entries[ref].expires = time.Now()
		store.expireLocked(time.Now())
		time.Sleep(20 * time.Millisecond) // Windows' clock moves in steps
	}
	store.mu.Unlock()
	unlock(refs[last], raws[last])
	if !bytes.Equal(payload, make([]byte, len(payload))) || !bytes.Equal(envelope, make([]byte, len(envelope))) {
		t.Fatal("the dropped vault was not wiped")
	}
	for _, ref := range refs[1:last] {
		locked, err := handle(VaultCustodyRequest{Reference: ref, Operation: "get"})
		if err != nil || len(locked.Value) == 0 || len(decodedCustody(t, locked.Value).Payload) != 0 {
			t.Fatalf("a locked vault that was not in the way changed: %v", err)
		}
	}
	if _, err := handle(VaultCustodyRequest{Reference: refs[0], Operation: "put", Generation: first.Generation, Value: raws[0], Unlock: true}); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatalf("a save from before the drop: %v", err)
	}
	if back, err := handle(VaultCustodyRequest{Reference: refs[0], Operation: "get"}); err != nil || len(back.Value) != 0 {
		t.Fatalf("the dropped vault came back: %v", err)
	}
}
func TestVaultCustodyRequiresExactOwnerBeforeReadingSecretBody(t *testing.T) {
	store := NewVaultCustodyStore()
	defer store.Close()
	for _, tc := range []struct {
		sid, path string
		peer      Peer
	}{
		{"", "/v1/vault-custody", Peer{UID: os.Geteuid() + 1}},
		{"", "/v1/vault-custody/handoff", Peer{UID: os.Geteuid() + 1}},
		{"S-1-5-21-owner", "/v1/vault-custody", Peer{SID: "S-1-5-18"}},
		{"S-1-5-21-owner", "/v1/vault-custody/handoff", Peer{SID: "S-1-5-18"}},
	} {
		server := &Server{config: ServerConfig{OwnerUID: os.Geteuid(), OwnerSID: tc.sid, Authorize: func(Peer) bool { return true }, VaultCustody: store}}
		secret := `{"operation":"export","private-marker-must-not-appear":1}`
		request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(secret))
		request.Header.Set("Content-Type", "application/json")
		request = request.WithContext(context.WithValue(request.Context(), peerContextKey{}, tc.peer))
		response := httptest.NewRecorder()
		server.handler().ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "private-marker") || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s admitted nonowner or disclosed request payload", tc.path)
		}
	}
}

// A replaced daemon hands its unlocked custody to the new one in memory and keeps no copy.
func TestVaultCustodyHandoffMovesCustodyToReplacementDaemon(t *testing.T) {
	ref, raw := vaultCustodyFixture(t)
	oldStore, newStore := NewVaultCustodyStore(), NewVaultCustodyStore()
	old, replacement := startVaultCustodySocket(t, oldStore), startVaultCustodySocket(t, newStore)
	begin := mustCustody(t, old, VaultCustodyRequest{Reference: ref, Operation: "begin", SessionID: "session_1"})
	saved := mustCustody(t, old, VaultCustodyRequest{Reference: ref, Operation: "put", SessionID: "session_1", Generation: begin.Generation, Lease: begin.Lease, Value: raw, Unlock: true})
	mustCustody(t, old, VaultCustodyRequest{Reference: ref, Operation: "end", SessionID: "session_1", Lease: begin.Lease})
	oldOwner, err := NewOwnerClient(old.socket, time.Second, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	handoff, err := oldOwner.VaultCustodyHandoff(context.Background(), VaultCustodyHandoff{Operation: "export"})
	if err != nil || len(handoff.Entries) != 1 {
		t.Fatalf("export entries=%d err=%v", len(handoff.Entries), err)
	}
	defer handoff.Clear()
	if left := mustCustody(t, old, VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_1"}); len(left.Value) != 0 {
		t.Fatal("old daemon kept custody after export")
	}
	newOwner, err := NewOwnerClient(replacement.socket, time.Second, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	// A client that read the fresh daemon before the handoff does not block it.
	mustCustody(t, replacement, VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_1"})
	if _, err := newOwner.VaultCustodyHandoff(context.Background(), handoff); err != nil {
		t.Fatal(err)
	}
	read := mustCustody(t, replacement, VaultCustodyRequest{Reference: ref, Operation: "get", SessionID: "session_1"})
	record := decodedCustody(t, read.Value)
	defer record.Clear()
	if len(record.Payload) == 0 || !read.ExpiresAt.Equal(saved.ExpiresAt) {
		t.Fatal("replacement daemon did not receive the unlocked custody with its expiry")
	}
	if _, err := newOwner.VaultCustodyHandoff(context.Background(), handoff); !errors.Is(err, ErrVaultCustodyStale) {
		t.Fatalf("second import err=%v", err)
	}
	if other, err := NewOwnerClient(replacement.socket, time.Second, os.Geteuid()+1); err != nil {
		t.Fatal(err)
	} else if _, err := other.VaultCustodyHandoff(context.Background(), VaultCustodyHandoff{Operation: "export"}); err == nil {
		t.Fatal("handoff client accepted a daemon run by another user")
	}
}
