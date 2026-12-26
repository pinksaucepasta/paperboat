package billing

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

func TestTunnelPauseTexts(t *testing.T) {
	ends := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	web := planlimits.TunnelMove{State: tunnelv1.DesiredPaused}
	raw := planlimits.TunnelMove{State: tunnelv1.DesiredPaused, Raw: true}
	for _, c := range []struct{ got, want string }{
		{endingText([]planlimits.TunnelMove{web, raw}, 10, 0, ends, false), "Pro ends on 5 January 2027. Then your TCP and UDP tunnels pause, and only your 10 oldest web tunnels keep running. Nothing is deleted."},
		{endingText([]planlimits.TunnelMove{raw}, 10, 0, ends, false), "Pro ends on 5 January 2027. Then your TCP and UDP tunnels pause. Nothing is deleted."},
		{endingText([]planlimits.TunnelMove{web}, 10, 0, ends, true), "Your payment failed. Unless it is paid, Pro ends on 5 January 2027. Then only your 10 oldest web tunnels keep running. Nothing is deleted."},
		{endingText([]planlimits.TunnelMove{{State: tunnelv1.DesiredActive}}, 10, 0, ends, false), ""},
		{pausedText(3, true), "3 tunnels are paused because Pro ended. They start again by themselves when you upgrade."},
		{pausedText(1, true), "1 tunnel is paused because Pro ended. It starts again by itself when you upgrade."},
		{pausedText(1, false), "1 tunnel is paused because it is over the Free plan's limit. It starts again by itself when you upgrade."},
	} {
		if c.got != c.want {
			t.Errorf("got  %s\nwant %s", c.got, c.want)
		}
	}
}
