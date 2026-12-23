package leasedispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// The dispatch carries the API request's reference; without one it sends none.
func TestDispatchForwardsAPISupportReference(t *testing.T) {
	reference := supportref.New()
	for _, c := range []struct {
		ctx  context.Context
		want string
	}{{supportref.WithContext(context.Background(), reference), reference}, {context.Background(), ""}} {
		now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
		request := testDispatchRequest()
		provider, err := mint.NewEphemeral(time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		got := "unset"
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, incoming *http.Request) {
			got = incoming.Header.Get(supportref.Header)
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(tunnellease.DispatchOutcome{Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration})
		}))
		resolver := &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: server.URL}}
		dispatcher, err := New(Config{Resolver: resolver, Signer: provider, Issuer: "issuer", Client: server.Client(), Timeout: time.Second, Now: func() time.Time { return now }, NewJTI: func() (string, error) { return "jti_tunnel_1", nil }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dispatcher.Dispatch(c.ctx, request); err != nil {
			t.Fatal(err)
		}
		server.Close()
		if got != c.want {
			t.Fatalf("Support-Reference = %q, want %q", got, c.want)
		}
	}
}
