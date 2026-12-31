package tunnelrouterules

import "testing"

func TestNewTunnelRefusesWhatItsKindCannotHave(t *testing.T) {
	for _, c := range []struct {
		tunnel NewTunnel
		want   string
	}{
		{NewTunnel{Scheme: "https", Access: "team", Subdomain: true, Domain: true, HostHeader: "app.example.test"}, ""},
		{NewTunnel{Scheme: "unix", Access: "private", People: true}, ""},
		{NewTunnel{Scheme: "tcp", Access: "private"}, ""},
		{NewTunnel{Scheme: "tcp"}, ""},
		{NewTunnel{Scheme: "udp", Access: "public"}, ""},
		{NewTunnel{Scheme: "udp"}, ""},
		{NewTunnel{Scheme: "udp", Access: "private"}, "access"},
		{NewTunnel{Scheme: "udp", Access: "team"}, "access"},
		{NewTunnel{Scheme: "udp", Access: "private", People: true}, "allow"},
		{NewTunnel{Scheme: "tcp", Access: "team"}, "access"},
		{NewTunnel{Scheme: "tcp", Access: "private", People: true}, "allow"},
		{NewTunnel{Scheme: "tcp", Domain: true}, "domain"},
		{NewTunnel{Scheme: "udp", Subdomain: true}, "subdomain"},
		{NewTunnel{Scheme: "tcp", HostHeader: "app"}, "host_header"},
		{NewTunnel{Scheme: "unix", HostHeader: "app"}, "host_header"},
		{NewTunnel{Scheme: "http", HostHeader: "localhost:3000"}, "host_header"},
	} {
		if got, why := c.tunnel.Problem(); got != c.want || (why == "") != (c.want == "") {
			t.Errorf("%+v: %q %q, want %q", c.tunnel, got, why, c.want)
		}
	}
}
