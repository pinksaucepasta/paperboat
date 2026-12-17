package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// G-59: behind an inspecting proxy whose CA is not trusted, pb ping printed four "lost" lines and nothing else. When
// no sample is answered it names what this computer's daemon reports, the untrusted certificate among it.
func TestPingLossNamesTheDaemonsHealth(t *testing.T) {
	snapshot := localapi.Snapshot{Health: []localapi.HealthItem{
		{Code: "control_plane_unavailable", Severity: "error", Title: "Control plane is unavailable: this computer does not trust the certificate it was shown (unknown authority)", Recovery: "Add your organization's CA certificate to the system trust store"},
		{Code: "update_available", Severity: "info", Title: "An update is available"},
	}}
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.readSnapshot = func(context.Context) (localapi.Snapshot, error) { return snapshot, nil }
	})
	var out bytes.Buffer
	explainPingLoss(ctx, &out)
	if got := out.String(); !strings.Contains(got, "does not trust the certificate") || !strings.Contains(got, "trust store") || strings.Contains(got, "update") {
		t.Fatalf("pb ping's loss explanation = %q, want the daemon's error items only", got)
	}
}
