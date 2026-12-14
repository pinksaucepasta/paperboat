//go:build linux || darwin

package hostruntimecmd

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// The sessions socket stays under the 100-byte Unix socket limit Descriptor.Validate enforces, with the longest real
// run dir (macOS: /var/run/paperboat, 18 bytes). Under a test root RunDir is "<root>/statedir-run", so a 5-byte root
// ("/var1") makes it exactly that long again.
func TestSessionsEndpointFitsTheSocketPathLimit(t *testing.T) {
	t.Setenv(localtestroot.EnvName, "/var1")
	if endpoint := sessionowner.SessionsEndpoint(strings.Repeat("a", 32)); len(endpoint) > 100 {
		t.Fatalf("%s is %d bytes", endpoint, len(endpoint))
	}
}
