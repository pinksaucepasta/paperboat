package tunnellease

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func TestLeaseFromAPIPreservesETagGeneration(t *testing.T) {
	value := api.TunnelLease{ID: "prv_generation_1", ETag: formatLeaseETag("prv_generation_1", 7)}
	lease := LeaseFromAPI(value)
	if lease.Generation != 7 || lease.ETag != value.ETag {
		t.Fatalf("lease generation=%d etag=%q", lease.Generation, lease.ETag)
	}
}
