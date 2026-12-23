//go:build darwin || linux || windows

package hostruntimecmd

import (
	"context"
	"log/slog"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// ensurePairCredentials persists what the host starts with, before it starts: the machine-control credential, which
// pairing requires, and beside it the peer identity, which the host registers itself when this attempt failed.
func ensurePairCredentials(ctx context.Context, stateRoot, controlURL string) error {
	endpoint := make(chan error, 1)
	go func() {
		endpoint <- hostruntime.PreparePairEndpoint(ctx, stateRoot, controlURL, api.SharedTransport())
	}()
	source, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: controlURL, StateRoot: stateRoot, Transport: api.SharedTransport(), Timeout: 15 * time.Second})
	if err == nil {
		_, err = source.EnsureInitial(ctx)
	}
	if endpointErr := <-endpoint; endpointErr != nil {
		slog.Warn("machine endpoint registration failed; the host registers it when it starts", "error", endpointErr)
	}
	return err
}
