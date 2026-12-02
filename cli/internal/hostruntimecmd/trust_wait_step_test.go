package hostruntimecmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// The certificate-dialog step ends ok when approved and with a warning (never failed) when it was not.
func TestTrustWaitStepEndsWithAWarningWhenNotApproved(t *testing.T) {
	for _, c := range []struct {
		ok   bool
		want string
	}{{true, "  ok ("}, {false, "  warning ("}} {
		var out bytes.Buffer
		machineguard.TrustWaitStep(&out, "Waiting for the certificate dialog...")(c.ok)
		if got := out.String(); !strings.HasPrefix(got, "Waiting for the certificate dialog...\n") || !strings.Contains(got, c.want) {
			t.Fatalf("ok=%v: output %q lacks %q", c.ok, got, c.want)
		}
	}
}
