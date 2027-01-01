// Package server serves the machine's API: terminals, exec, files, SSH streams and the console's encrypted channels.
package server

import (
	"context"
	"encoding/json"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// controlPlaneActions are what the server asks of a terminal over the plain route: start it, look whether it runs, and
// end it. Everything else needs an encrypted channel.
var controlPlaneActions = []string{"create", "snapshot", "close", "delete"}

// controlPlaneFields are what an answer to the server may say about a terminal. What it shows, where it is, what runs in
// it and who is attached is for the people who may see it (shared/terminaldetails).
var controlPlaneFields = []string{"id", "name", "state", "generation", "earliest_sequence", "latest_sequence", "exit", "existing"}

// lifecycleOnly keeps controlPlaneFields of a terminal answer.
func lifecycleOnly(outcome operation.Outcome) operation.Outcome {
	if outcome.ErrorCode != "" {
		return outcome
	}
	var full map[string]json.RawMessage
	if json.Unmarshal(outcome.Result, &full) != nil {
		return failure("unavailable")
	}
	kept := map[string]json.RawMessage{}
	for _, name := range controlPlaneFields {
		if value, ok := full[name]; ok {
			kept[name] = value
		}
	}
	return result(kept)
}

// ControlPlaneAuthorizer marks every connection of the plain runtime route (Authorization.ControlPlane).
func ControlPlaneAuthorizer(factory AuthorizerFactory) AuthorizerFactory {
	return func(token string) (Authorizer, error) {
		authorizer, err := factory(token)
		if err != nil || authorizer == nil {
			return nil, err
		}
		return controlPlaneAuthorizer{authorizer}, nil
	}
}

type controlPlaneAuthorizer struct{ Authorizer }

func (a controlPlaneAuthorizer) Authorize(ctx context.Context, frame protocol.Frame) (Authorization, error) {
	authorization, err := a.Authorizer.Authorize(ctx, frame)
	authorization.ControlPlane = true
	return authorization, err
}

func (a controlPlaneAuthorizer) CloseAuthorization() {
	if closer, ok := a.Authorizer.(AuthorizationCloser); ok {
		closer.CloseAuthorization()
	}
}
