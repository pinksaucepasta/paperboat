package main

import (
	"io"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/metrics/schema"
)

// The committed docs/metrics.json is current.
func TestCommittedSchemaMatchesMetrics(t *testing.T) {
	if err := schema.Run([]string{"../../docs/metrics.json"}, io.Discard, buildMetrics, nil); err != nil {
		t.Fatal(err)
	}
}
