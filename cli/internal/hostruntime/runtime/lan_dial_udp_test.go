//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

// A UDP target passes the checks of a TCP dial before any socket is opened, and is the address that was checked.
func TestLANUDPTargetIsCheckedLikeADial(t *testing.T) {
	for name, c := range map[string]struct {
		kind, target, service string
		answers               []string
		want                  string
	}{
		"published name":        {nativeprivate.KindLANService, "nas.example.test:53", "nas.example.test", []string{"192.168.1.20"}, "192.168.1.20:53"},
		"name to loopback":      {nativeprivate.KindLANService, "nas.example.test:53", "nas.example.test", []string{"127.0.0.1"}, ""},
		"name to this machine":  {nativeprivate.KindLANService, "nas.example.test:53", "nas.example.test", []string{"192.168.1.20", "192.168.1.10"}, ""},
		"another host":          {nativeprivate.KindLANService, "192.168.1.21:53", "192.168.1.20", nil, ""},
		"machine's own service": {"machine_service", "127.0.0.1:53", "", nil, "127.0.0.1:53"},
	} {
		t.Run(name, func(t *testing.T) {
			var dialed []string
			answer := &lanAuthorityAnswer{}
			if c.service != "" {
				answer.kind, answer.target = "host", c.service
			}
			d := lanTestDialer(answer, map[string][]string{"nas.example.test": c.answers}, &dialed)
			b := lanDialBinding(c.kind, c.target)
			b.RouteID, b.Protocol, b.TargetScheme = "udp:53", "udp", "udp"
			if c.service != "" {
				if err := d.validate(context.Background(), b); err != nil {
					if c.want == "" && len(dialed) == 0 {
						return // refused with the binding
					}
					t.Fatal(err)
				}
			}
			got, err := d.UDPTarget(context.Background(), b)
			if c.want == "" {
				if !errors.Is(err, errLANTargetRefused) || len(dialed) != 0 {
					t.Fatalf("%v %v, dialed %v; want refused before any dial", got, err, dialed)
				}
				return
			}
			if err != nil || got.String() != c.want {
				t.Fatalf("%v %v, want %s", got, err, c.want)
			}
		})
	}
}
