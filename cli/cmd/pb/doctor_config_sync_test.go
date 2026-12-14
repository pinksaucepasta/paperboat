package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// win-diff-3 F5: config sync runs inside the host child, so doctor called it active whenever that process ran, even
// while it was still starting, not enrolled or failing. It is active only with a ready host child of an enrolled
// machine, invalid while the host child keeps failing, and not "inactive" when paperboatd could not be asked.
func TestConfigSyncStateReadsTheHostChildsRealState(t *testing.T) {
	for _, test := range []struct {
		name     string
		status   adminapi.Status
		err      error
		enrolled bool
		want     string
	}{
		{"ready and enrolled", adminapi.Status{HostRunning: true, HostReady: true}, nil, true, "active"},
		{"running, not ready yet", adminapi.Status{HostRunning: true}, nil, true, "installed_inactive"},
		{"ready, not enrolled", adminapi.Status{HostRunning: true, HostReady: true}, nil, false, "installed_inactive"},
		{"host child keeps failing", adminapi.Status{HostRunning: true, HostFailure: "the host child ended (exit 1)"}, nil, true, "invalid"},
		{"paperboatd stopped", adminapi.Status{}, adminapi.ErrUnavailable, true, "installed_inactive"},
		{"status unreadable", adminapi.Status{}, errors.New("the Paperboat service sent a status this pb cannot read"), true, "installed_unknown"},
	} {
		if got := configSyncStateOf(test.status, test.err, test.enrolled); got != test.want {
			t.Errorf("%s: %s, want %s", test.name, got, test.want)
		}
	}
}
