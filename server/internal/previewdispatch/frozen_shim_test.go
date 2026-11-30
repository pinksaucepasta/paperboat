package previewdispatch

import (
	"context"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
)

// The frozen-edge tests reach the edge-selection and health hooks only through these three helpers,
// so the same tests also run against the transport before the fix (with no-op helpers).

func frozenOrder(ctx context.Context, edges []runtimeattachment.EdgeCandidate) []runtimeattachment.EdgeCandidate {
	return runtimeattachment.OrderAvoided(ctx, edges)
}

func frozenHealth(transport *http.Transport) { runtimeattachment.ConfigureEdgeHealth(transport) }

func frozenConfig(config Config, prune func(context.Context, string) (int, error)) Config {
	config.AttemptTimeout = 500 * time.Millisecond
	config.Prune = prune
	return config
}
