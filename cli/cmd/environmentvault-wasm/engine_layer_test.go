package main

import (
	"bytes"
	"context"
	"testing"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

func hostRecipient(t *testing.T, account, machine string) (layerRecipient, hybridkemtest.Key) {
	t.Helper()
	private, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return layerRecipient{RecipientAccount: account, MachineID: machine, InstallationGeneration: 1, HostKeyGeneration: 1, HostPublic: encoded(private.Public), FenceGeneration: 1}, private
}

func layerRequest(v vaultState, anchor scopeState, r layerRecipient) request {
	return request{Action: "host-layer", Vault: v, Scope: &anchor, WorkspaceID: anchor.WorkspaceID, LayerRecipient: &r, Operation: "operation_test"}
}

func TestHostLayerSealsOnlyToBoundRecipientAndOpensNatively(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	anchor := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	recipient, private := hostRecipient(t, v.Account, "machine-one")
	out, err := e.run(ctx, layerRequest(v, anchor, recipient))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := decode(out.(map[string]string)["envelope"])
	if err != nil {
		t.Fatal(err)
	}
	protection, err := env.PasswordVaultProtection(e.raw)
	if err != nil {
		t.Fatal(err)
	}
	layer, err := env.ParseVaultLayer(raw, protection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	key, err := env.OpenVaultScopeKey(ctx, layer, layer.Claims, private.Private)
	if err != nil {
		t.Fatal(err)
	}
	// The host opens the same record key the writer derives for variable records.
	want, err := env.VaultRecordKey(e.keys.PersonalKey, "personal", "personal", v.Account, "", e.keys.PersonalEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, want) {
		t.Fatal("host layer did not carry the record key")
	}
}

func TestHostLayerRefusesForgedOrUnboundRecipients(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	anchor := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	good, goodKey := hostRecipient(t, v.Account, "machine-one")
	override := createAnchor(t, e, v, "personal", "personal", v.Account, "machine-one")
	lowOrder := good
	lowOrder.HostPublic = encoded(append(bytes.Clone(goodKey.Public[:hybridkem.PublicKeySize-32]), make([]byte, 32)...))
	shortKey := good
	shortKey.HostPublic = encoded([]byte{1, 2, 3})
	notBase64 := good
	notBase64.HostPublic = "!!"
	otherAccount := good
	otherAccount.RecipientAccount = "someone-else"
	noGeneration := good
	noGeneration.HostKeyGeneration = 0
	brokenChain := good
	brokenChain.DeliveryGeneration = 1 // a prior delivery needs its document id
	for name, c := range map[string]struct {
		anchor    scopeState
		recipient layerRecipient
	}{
		"all-zero host key":           {anchor, lowOrder},
		"short host key":              {anchor, shortKey},
		"malformed host key":          {anchor, notBase64},
		"another account":             {anchor, otherAccount},
		"no host key generation":      {anchor, noGeneration},
		"delivery chain without id":   {anchor, brokenChain},
		"override for another device": {override, func() layerRecipient { r, _ := hostRecipient(t, v.Account, "machine-two"); return r }()},
	} {
		if _, err := e.run(ctx, layerRequest(v, c.anchor, c.recipient)); err == nil {
			t.Fatalf("%s: forged recipient was sealed to", name)
		}
	}
	if _, err := e.run(ctx, layerRequest(v, override, good)); err != nil {
		t.Fatalf("matching device override refused: %v", err)
	}
}

func TestTeamLayerRecipientMustBeActiveReader(t *testing.T) {
	team := &teamState{ID: "team-one", Members: []teamMember{
		{AccountID: "reader", Active: true, EnvPermission: "read"},
		{AccountID: "gone", Active: false, EnvPermission: "write"},
		{AccountID: "none", Active: true, EnvPermission: ""},
	}}
	claims := env.VaultScopeClaims{OwnerKind: "team", OwnerID: "team-one", WorkspaceID: "team-one"}
	for account, ok := range map[string]bool{"reader": true, "gone": false, "none": false, "stranger": false} {
		err := authorizeLayerRecipient("writer", claims, team, layerRecipient{RecipientAccount: account, MachineID: "m", InstallationGeneration: 1, HostKeyGeneration: 1})
		if (err == nil) != ok {
			t.Fatalf("recipient %q: err=%v want ok=%v", account, err, ok)
		}
	}
	teamsOwn := layerRecipient{RecipientAccount: "gone", MachineID: "m", InstallationGeneration: 1, HostKeyGeneration: 1, TeamOwned: true}
	if err := authorizeLayerRecipient("writer", claims, team, teamsOwn); err != nil {
		t.Fatalf("the team's own machine after its enroller left: %v", err)
	}
	if authorizeLayerRecipient("writer", env.VaultScopeClaims{OwnerKind: "personal", OwnerID: "writer", WorkspaceID: "team-one"}, team, teamsOwn) == nil {
		t.Fatal("private ENV sealed to a machine somebody else enrolled")
	}
	if authorizeLayerRecipient("writer", claims, nil, layerRecipient{RecipientAccount: "reader", MachineID: "m", InstallationGeneration: 1, HostKeyGeneration: 1}) == nil {
		t.Fatal("team layer without team state accepted")
	}
}
