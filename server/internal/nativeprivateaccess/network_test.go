package nativeprivateaccess

import "testing"

func TestServiceTargetHolds(t *testing.T) {
	for _, c := range []struct {
		kind, target, address string
		want                  bool
	}{
		{"host", "192.168.1.10", "192.168.1.10:9999", true},
		{"host", "192.168.1.10", "192.168.1.11:22", false},
		{"host", "nas.home.example", "nas.home.example:445", true},
		{"host", "nas.home.example", "192.168.1.10:445", false},
		{"host_port", "192.168.1.10", "192.168.1.10:8000", true},
		{"host_port", "192.168.1.10", "192.168.1.10:22", false},
		{"host_port", "192.168.1.10", "192.168.1.11:8000", false},
		{"subnet", "10.1.0.0/24", "10.1.0.7:22", true},
		{"subnet", "10.1.0.0/24", "10.2.0.7:22", false},
		{"subnet", "10.1.0.0/24", "printer.home.example:22", false},
		{"subnet", "fd12:3456::/48", "[fd12:3456::7]:22", true},
		// ranges wider than a publish accepts never hold, so a stored one cannot act as an exit node
		{"subnet", "0.0.0.0/0", "93.184.216.34:443", false},
		{"subnet", "10.0.0.0/8", "10.1.0.7:22", false},
		{"subnet", "::/0", "[2001:db8::1]:443", false},
		{"port", "", "127.0.0.1:22", false},
	} {
		if got := serviceTargetHolds(c.kind, c.target, 8000, "tcp", c.address); got != c.want {
			t.Errorf("%s %s %s: %v, want %v", c.kind, c.target, c.address, got, c.want)
		}
	}
}
