//go:build windows

package updated

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
)

type scriptedAuthorizer struct{ live, cached error }

func (a scriptedAuthorizer) AuthorizeRecovery(context.Context, string, string, string) error {
	return a.live
}
func (a scriptedAuthorizer) AuthorizeOfflineRecovery(context.Context, string, string, string) error {
	return a.cached
}

// Update matrix S11 (2026-12-05): every Windows upgrade from a local file failed "recovering prior installation
// state" while the server was unreachable. The last verified signed metadata decides then; a live revocation and
// an expired or missing cache still refuse.
func TestWindowsRecoveryAuthorizationWorksOffline(t *testing.T) {
	ctx := t.Context()
	identity := installsource.Source{Version: "1", Architecture: "amd64"}
	unreachable := errors.New("dial tcp: i/o timeout")
	stale := errors.New("cached metadata expired")
	for name, c := range map[string]struct {
		source scriptedAuthorizer
		ok     bool
	}{
		"online":                        {scriptedAuthorizer{}, true},
		"offline, cached proof":         {scriptedAuthorizer{live: unreachable}, true},
		"offline, cache expired":        {scriptedAuthorizer{live: unreachable, cached: stale}, false},
		"revoked online":                {scriptedAuthorizer{live: workerupdate.ErrReleaseRevoked}, false},
		"offline, revoked in the cache": {scriptedAuthorizer{live: unreachable, cached: workerupdate.ErrReleaseRevoked}, false},
	} {
		if err := authorizeWindowsNativeRecovery(ctx, c.source, identity, false); (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, c.ok)
		}
	}
}
