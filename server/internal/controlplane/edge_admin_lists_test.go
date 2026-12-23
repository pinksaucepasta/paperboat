package controlplane

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

func TestAdminListsSigningKeys(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	actorID := "keylist_admin_" + suffix
	seedRecoveryUser(t, store, actorID, "keylist_"+suffix)
	setOperatorRole(t, store, actorID, "admin")
	service := NewEdgeService(store, "test")
	notBefore := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	prefix := "kl" + suffix
	signer, err := mint.New([]mint.Key{{ID: "a-active", PrivateKey: ed25519.NewKeyFromSeed(make([]byte, 32))}, {ID: prefix + "-old", PrivateKey: ed25519.NewKeyFromSeed([]byte("keylist-old-seed-0123456789abcde"))}}, "a-active", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	service.SetSigner(signer)
	if err := service.RevokeSigningKey(ctx, actorID, prefix+"_sk", prefix+"-old", "rotated", notBefore); err != nil {
		t.Fatal(err)
	}
	keys, err := service.ListSigningKeys(ctx, actorID)
	if err != nil || keys.Total != 2 || len(keys.Items) != 2 {
		t.Fatalf("signing keys = %+v err=%v", keys, err)
	}
	if !keys.Items[0].Active || keys.Items[0].RevokedAt != nil || keys.Items[1].ID != prefix+"-old" || keys.Items[1].RevokedAt == nil || keys.Items[1].Reason != "rotated" {
		t.Fatalf("signing key states = %+v", keys.Items)
	}

	setOperatorRole(t, store, actorID, "operations")
	if _, err := service.ListSigningKeys(ctx, actorID); !errors.Is(err, ErrAdminMutationForbidden) {
		t.Fatalf("operations signing keys err = %v", err)
	}
}
