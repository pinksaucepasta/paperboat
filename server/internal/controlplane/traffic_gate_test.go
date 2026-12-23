package controlplane

import (
	"context"
	"slices"
	"time"
)

// spent is a TrafficGate for which the named accounts or workspaces used their included traffic. The SQL that decides that is
// server/ee/bandwidthgate's and is tested there.
type spent []string

func (s spent) Denied(_ context.Context, key string, _ time.Time) bool {
	return slices.Contains(s, key)
}

func (s spent) DeniedAmong(ctx context.Context, keys []string, at time.Time, _ int) []string {
	var out []string
	for _, key := range keys {
		if s.Denied(ctx, key, at) {
			out = append(out, key)
		}
	}
	return out
}
