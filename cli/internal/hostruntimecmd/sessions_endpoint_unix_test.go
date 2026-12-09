//go:build linux || darwin

package hostruntimecmd

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The sessions socket stays under the 100-byte Unix socket limit Descriptor.Validate enforces, with the longest real
// base (macOS: /Library/Application Support/Paperboat, run /var/run/paperboat).
func TestSessionsEndpointFitsTheSocketPathLimit(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest("/Library/Application Support/Paperboat", "/var/run/paperboat"))
	if endpoint := sessionowner.SessionsEndpoint(strings.Repeat("a", 32)); len(endpoint) > 100 {
		t.Fatalf("%s is %d bytes", endpoint, len(endpoint))
	}
}
