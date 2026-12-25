package main

import (
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

func sharingPublic(t *testing.T, e *engine) string {
	t.Helper()
	private, err := hybridkemtest.KeyOf(e.keys.SharingPrivate)
	if err != nil {
		t.Fatal(err)
	}
	return encoded(private.Public)
}

func secondVault(t *testing.T, account string) (*engine, vaultState) {
	t.Helper()
	e := &engine{}
	if _, err := e.run(context.Background(), request{Action: "initialize", Vault: vaultState{Issuer: "https://control.example", Account: account}, Password: account + " password"}); err != nil {
		t.Fatal(err)
	}
	v := stateFrom(t, e.pendingRaw)
	if _, err := e.run(context.Background(), request{Action: "commit", Vault: v}); err != nil {
		t.Fatal(err)
	}
	return e, v
}

// The team recording key is made for its first viewer, shared to the next one by a holder, and opens a
// recording's segments only for a viewer who holds a copy; a tampered segment is refused.
func TestRecordingKeyCreateGrantOpenAndRead(t *testing.T) {
	ctx := context.Background()
	alice, a := initialized(t)
	defer alice.clear()
	bob, b := secondVault(t, "account-bob")
	defer bob.clear()
	carol, c := secondVault(t, "account-carol")
	defer carol.clear()

	out, err := alice.run(ctx, request{Action: "recording-key-create", TeamID: "team-one", Viewers: []recordingViewer{{AccountID: a.Account, SharingPublicKey: sharingPublic(t, alice)}}})
	if err != nil {
		t.Fatal(err)
	}
	created := out.(map[string]any)
	key := created["key"].(map[string]any)
	grants := created["grants"].([]recordingGrant)
	if key["generation"] != 1 || len(grants) != 1 || grants[0].AccountID != a.Account {
		t.Fatalf("create %+v", created)
	}
	out, err = alice.run(ctx, request{Action: "recording-key-grant", TeamID: "team-one", Generation: 1, Sealed: grants[0].Sealed, Viewers: []recordingViewer{{AccountID: b.Account, SharingPublicKey: sharingPublic(t, bob)}}})
	if err != nil {
		t.Fatal(err)
	}
	bobCopy := out.(map[string]any)["grants"].([]recordingGrant)[0].Sealed
	if _, err := carol.run(ctx, request{Action: "recording-key-grant", TeamID: "team-one", Generation: 1, Sealed: bobCopy, Viewers: []recordingViewer{{AccountID: c.Account, SharingPublicKey: sharingPublic(t, carol)}}}); err == nil {
		t.Fatal("a viewer without a copy shared the key")
	}

	// A machine records with the public key.
	public, _ := decode(key["public_key"].(string))
	const id = "rec_00000000-0000-4000-8000-000000000001"
	dataKey, _ := recording.NewDataKey()
	sealedKey, err := recording.SealDataKey(public, id, 1, dataKey)
	if err != nil {
		t.Fatal(err)
	}
	text := recording.EventLine(time.Second, recording.CodeOutput, "hello")
	file, err := recording.EncodeSegment(recording.SegmentHeader{Recording: id, KeyGeneration: 1, SealedKey: sealedKey, Final: true}, dataKey, text)
	if err != nil {
		t.Fatal(err)
	}

	open := request{Action: "recording-open", TeamID: "team-one", RecordingID: id, KeyGeneration: 1, ViewerKey: &recordingSealed{Generation: 1, Sealed: bobCopy}}
	if _, err := carol.run(ctx, request{Action: open.Action, TeamID: open.TeamID, RecordingID: id, KeyGeneration: 1, ViewerKey: open.ViewerKey}); err == nil {
		t.Fatal("another viewer's copy opened the recording")
	}
	out, err = bob.run(ctx, open)
	if err != nil {
		t.Fatal(err)
	}
	handle := out.(map[string]string)["handle"]
	tampered := append([]byte(nil), file...)
	tampered[len(tampered)-1] ^= 1
	if _, err := bob.run(ctx, request{Action: "recording-segment", Handle: handle, File: encoded(tampered)}); err == nil {
		t.Fatal("a tampered segment opened")
	}
	out, err = bob.run(ctx, request{Action: "recording-segment", Handle: handle, File: encoded(file)})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(map[string]any); got["text"] != string(text) || got["final"] != true {
		t.Fatalf("segment %+v", got)
	}
	if _, err := bob.run(ctx, request{Action: "recording-close", Handle: handle}); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.run(ctx, request{Action: "recording-segment", Handle: handle, File: encoded(file)}); err == nil {
		t.Fatal("a closed handle read a segment")
	}
	// An exec recording's sealed command line opens for a holder only, and only untampered.
	sealedCommand, err := recording.SealCommand(public, id, 1, "ls -la '/tmp/a b'")
	if err != nil {
		t.Fatal(err)
	}
	command := request{Action: "recording-names-open", TeamID: "team-one", RecordingID: id, KeyGeneration: 1, ViewerKey: open.ViewerKey, CommandSealed: encoded(sealedCommand)}
	out, err = bob.run(ctx, command)
	if err != nil || out.(map[string]string)["command"] != "ls -la '/tmp/a b'" {
		t.Fatalf("command = %+v, %v", out, err)
	}
	if _, err := carol.run(ctx, command); err == nil {
		t.Fatal("another viewer's copy opened the command")
	}
	// A holder seals a new name, which opens beside the command; one who holds no copy seals none.
	naming := request{Action: "recording-name-seal", TeamID: "team-one", RecordingID: id, KeyGeneration: 1, ViewerKey: open.ViewerKey, Name: "nightly deploy"}
	if _, err := carol.run(ctx, naming); err == nil {
		t.Fatal("another viewer's copy sealed a name")
	}
	out, err = bob.run(ctx, naming)
	if err != nil {
		t.Fatal(err)
	}
	named := command
	named.NameSealed = out.(map[string]string)["name_sealed"]
	if out, err = bob.run(ctx, named); err != nil || out.(map[string]string)["name"] != "nightly deploy" || out.(map[string]string)["command"] != "ls -la '/tmp/a b'" {
		t.Fatalf("names = %+v, %v", out, err)
	}
	naming.Name = "two\nlines"
	if _, err := bob.run(ctx, naming); err == nil {
		t.Fatal("a name of two lines was sealed")
	}
	sealedCommand[len(sealedCommand)-1] ^= 1
	tamperedCommand := command
	tamperedCommand.CommandSealed = encoded(sealedCommand)
	if _, err := bob.run(ctx, tamperedCommand); err == nil {
		t.Fatal("a tampered command opened")
	}
	otherRecording := command
	otherRecording.RecordingID = "rec_00000000-0000-4000-8000-000000000002"
	if _, err := bob.run(ctx, otherRecording); err == nil {
		t.Fatal("a command opened under another recording's id")
	}
	// Sharing: a holder makes the link, and its secret alone reads this recording and its name, without a vault; it
	// opens no other recording, and another holder of the key gets the same link again.
	sharing := request{Action: "recording-share-create", TeamID: "team-one", RecordingID: id, KeyGeneration: 1, ViewerKey: open.ViewerKey, KeySealed: encoded(sealedKey.Bytes()), NameSealed: named.NameSealed, CommandSealed: command.CommandSealed}
	if _, err := carol.run(ctx, sharing); err == nil {
		t.Fatal("another viewer's copy shared the recording")
	}
	out, err = bob.run(ctx, sharing)
	if err != nil {
		t.Fatal(err)
	}
	share := out.(map[string]string)
	secret := request{Action: "recording-share-secret", TeamID: "team-one", RecordingID: id, KeyGeneration: 1, ViewerKey: open.ViewerKey, SecretSealed: share["secret_sealed"]}
	if out, err = bob.run(ctx, secret); err != nil || out.(map[string]string)["secret"] != share["secret"] {
		t.Fatalf("the link read again = %v", err)
	}
	if _, err := carol.run(ctx, secret); err == nil {
		t.Fatal("another viewer's copy opened the link's secret")
	}
	visitor := &engine{}
	defer visitor.clear()
	visit := request{Action: "recording-share-open", RecordingID: id, KeyGeneration: 1, Secret: share["secret"], KeySealed: share["key_sealed"], NameSealed: share["name_sealed"]}
	out, err = visitor.run(ctx, visit)
	if err != nil || out.(map[string]string)["name"] != "nightly deploy" {
		t.Fatalf("visit = %+v, %v", out, err)
	}
	if out, err = visitor.run(ctx, request{Action: "recording-segment", Handle: out.(map[string]string)["handle"], File: encoded(file)}); err != nil || out.(map[string]any)["text"] != string(text) {
		t.Fatalf("a visitor's segment = %+v, %v", out, err)
	}
	elsewhere := visit
	elsewhere.RecordingID = "rec_00000000-0000-4000-8000-000000000002"
	cut := visit
	cut.Secret = cut.Secret[:20]
	for name, bad := range map[string]request{"another recording": elsewhere, "half a link": cut} {
		if _, err := visitor.run(ctx, bad); err == nil {
			t.Fatalf("a share opened %s", name)
		}
	}
	naming.Name, naming.SecretSealed = "weekly deploy", share["secret_sealed"]
	if out, err = bob.run(ctx, naming); err != nil {
		t.Fatal(err)
	}
	visit.NameSealed = out.(map[string]string)["share_name_sealed"]
	if out, err = visitor.run(ctx, visit); err != nil || out.(map[string]string)["name"] != "weekly deploy" {
		t.Fatalf("the shared page after a rename = %+v, %v", out, err)
	}
	// Locking drops open recordings.
	out, _ = bob.run(ctx, open)
	handle = out.(map[string]string)["handle"]
	if _, err := bob.run(ctx, request{Action: "lock"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.run(ctx, request{Action: "recording-segment", Handle: handle, File: encoded(file)}); err == nil {
		t.Fatal("a recording stayed open after lock")
	}
	if _, err := bob.run(ctx, command); err == nil {
		t.Fatal("a locked vault opened a command")
	}
}

// A holder replaces the team key in the browser worker: the new generation is a successor signed by generation 1's
// signing key (what machines check), every viewer gets a copy of it, an old recording stays readable through the
// chain link, and a member without a copy cannot replace it.
func TestRecordingKeyRotateKeepsOldRecordingsReadable(t *testing.T) {
	ctx := context.Background()
	alice, a := initialized(t)
	defer alice.clear()
	bob, b := secondVault(t, "account-bob")
	defer bob.clear()
	carol, _ := secondVault(t, "account-carol")
	defer carol.clear()
	viewers := []recordingViewer{{AccountID: a.Account, SharingPublicKey: sharingPublic(t, alice)}, {AccountID: b.Account, SharingPublicKey: sharingPublic(t, bob)}}

	out, err := alice.run(ctx, request{Action: "recording-key-create", TeamID: "team-one", Viewers: viewers[:1]})
	if err != nil {
		t.Fatal(err)
	}
	created := out.(map[string]any)
	first := created["key"].(map[string]any)
	copy1 := created["grants"].([]recordingGrant)[0].Sealed

	// A recording made under generation 1.
	public, _ := decode(first["public_key"].(string))
	const id = "rec_00000000-0000-4000-8000-000000000002"
	dataKey, _ := recording.NewDataKey()
	sealedKey, err := recording.SealDataKey(public, id, 1, dataKey)
	if err != nil {
		t.Fatal(err)
	}
	text := recording.EventLine(time.Second, recording.CodeOutput, "before the replacement")
	file, err := recording.EncodeSegment(recording.SegmentHeader{Recording: id, KeyGeneration: 1, SealedKey: sealedKey, Final: true}, dataKey, text)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := carol.run(ctx, request{Action: "recording-key-rotate", TeamID: "team-one", Generation: 1, Sealed: copy1, Viewers: viewers}); err == nil {
		t.Fatal("a member without a copy of the key replaced it")
	}
	out, err = alice.run(ctx, request{Action: "recording-key-rotate", TeamID: "team-one", Generation: 1, Sealed: copy1, Viewers: viewers})
	if err != nil {
		t.Fatal(err)
	}
	rotated := out.(map[string]any)
	second := rotated["key"].(map[string]any)
	if second["generation"] != int64(2) {
		t.Fatalf("generation %v", second["generation"])
	}
	// The new generation is a successor signed by generation 1's signing key.
	decodeKey := func(key map[string]any, generation int64) wire.Key {
		out := wire.Key{Generation: generation}
		out.PublicKey, _ = decode(key["public_key"].(string))
		out.SigningPublicKey, _ = decode(key["signing_public_key"].(string))
		if reset, ok := key["reset_public_key"].(string); ok && reset != "" {
			out.ResetPublicKey, _ = decode(reset)
		}
		if signature, ok := key["rotation_signature"].(string); ok {
			out.RotationSignature, _ = decode(signature)
		}
		return out
	}
	if !wire.VerifyRotation("team-one", decodeKey(first, 1), decodeKey(second, 2)) {
		t.Fatal("the replacement is not a signed successor of generation 1")
	}
	grants := rotated["grants"].([]recordingGrant)
	if len(grants) != 2 {
		t.Fatalf("every viewer gets a copy of the new generation: %d", len(grants))
	}
	// Bob holds only the new copy and the chain link: the old recording opens, and so does the new generation.
	var bobCopy2 string
	for _, grant := range grants {
		if grant.AccountID == b.Account {
			bobCopy2 = grant.Sealed
		}
	}
	open := request{Action: "recording-open", TeamID: "team-one", RecordingID: id, KeyGeneration: 1, ViewerKey: &recordingSealed{Generation: 2, Sealed: bobCopy2}, Chain: []recordingLink{{Generation: 2, SealedPrevious: rotated["sealed_previous"].(string)}}}
	out, err = bob.run(ctx, open)
	if err != nil {
		t.Fatalf("a recording made before the replacement must stay readable: %v", err)
	}
	handle := out.(map[string]string)["handle"]
	read, err := bob.run(ctx, request{Action: "recording-segment", Handle: handle, File: encoded(file)})
	if err != nil || read.(map[string]any)["text"] != string(text) {
		t.Fatalf("segment %v %v", read, err)
	}
	// Without the chain link the old generation does not open.
	open.Chain = nil
	if _, err := bob.run(ctx, open); err == nil {
		t.Fatal("generation 1 opened without the chain link")
	}
}

// The team owner resets a key nobody holds, in the browser worker: the worker's ENV writer key signs the next
// generation, which verifies under the reset key the old generation carries; another account's worker cannot, and
// no link to the old generation is made.
func TestRecordingKeyResetIsSignedByTheOwnersWriterKey(t *testing.T) {
	ctx := context.Background()
	owner, a := initialized(t)
	defer owner.clear()
	other, b := secondVault(t, "account-other")
	defer other.clear()
	resetPublic := ed25519.NewKeyFromSeed(owner.keys.WriterSeed).Public().(ed25519.PublicKey)
	viewers := []recordingViewer{{AccountID: a.Account, SharingPublicKey: sharingPublic(t, owner)}, {AccountID: b.Account, SharingPublicKey: sharingPublic(t, other)}}
	request := request{Action: "recording-key-reset", TeamID: "team-one", Generation: 1, ResetPublicKey: encoded(resetPublic), Viewers: viewers}

	out, err := owner.run(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	reset := out.(map[string]any)
	key := reset["key"].(map[string]any)
	next := wire.Key{Generation: 2}
	next.PublicKey, _ = decode(key["public_key"].(string))
	next.SigningPublicKey, _ = decode(key["signing_public_key"].(string))
	next.ResetPublicKey, _ = decode(key["reset_public_key"].(string))
	next.ResetSignature, _ = decode(key["reset_signature"].(string))
	previous := wire.Key{Generation: 1, PublicKey: make([]byte, hybridkem.PublicKeySize), SigningPublicKey: make([]byte, 32), ResetPublicKey: resetPublic}
	if key["generation"] != int64(2) || !wire.VerifyReset("team-one", previous, next) || wire.VerifyRotation("team-one", previous, next) {
		t.Fatalf("the reset is not a reset successor signed by the owner's writer key: %+v", key)
	}
	if grants := reset["grants"].([]recordingGrant); len(grants) != 2 {
		t.Fatalf("every viewer gets a copy of the new generation: %d", len(grants))
	}
	if _, ok := reset["sealed_previous"]; ok {
		t.Fatal("a reset has no previous bundle to seal")
	}
	if _, err := other.run(ctx, request); err == nil {
		t.Fatal("another account's worker reset the team's key")
	}
	request.Generation = 0
	if _, err := owner.run(ctx, request); err == nil {
		t.Fatal("a reset without a generation was made")
	}
}
