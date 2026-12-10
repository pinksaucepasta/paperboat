package sessionowner

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

// Connect authenticates the store and exact registered source before use.
func Connect(ctx context.Context, d Descriptor) (*workloadbridge.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, ownerInspectionTimeout)
	defer cancel()
	if err := d.Validate(); err != nil {
		return nil, err
	}
	token, err := ReadCapability(d)
	if err != nil {
		return nil, err
	}
	client, err := workloadbridge.NewClient(d.Endpoint, token, d.Generation, 1, d.OwnerSID)
	if err != nil {
		return nil, err
	}
	identity, err := client.OwnerIdentity(ctx)
	if err == nil && (identity.Schema != Schema || identity.Generation != d.Generation || identity.ExecutableSHA256 != d.Source.SHA256) {
		err = ErrInvalid
	}
	if err == nil && identity.Retired {
		err = session.ErrManagerStopped
	}
	if err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

// WaitReady is bounded native-start readiness, not a retry of a mutation.
func WaitReady(ctx context.Context, d Descriptor) (*workloadbridge.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		client, err := Connect(ctx, d)
		if err == nil {
			return client, nil
		}
		if !errors.Is(err, session.ErrOwnerUnavailable) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), err)
		case <-tick.C:
		}
	}
}

func connectedOwner(d Descriptor, client *workloadbridge.Client) Owner {
	return Owner{Descriptor: d, Identity: workloadbridge.OwnerIdentity{Schema: Schema, Generation: d.Generation, ExecutableSHA256: d.Source.SHA256}, Call: func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		return client.Call(ctx, "session", op, body)
	}}
}
