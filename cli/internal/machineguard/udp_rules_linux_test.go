//go:build linux

package machineguard

import (
	"fmt"
	"net"
	"strings"
	"testing"
)

// A UDP port gets its own rules beside the TCP port of the same number, and only the guard's socket takes its packets.
func TestLinuxRulesForAUDPPort(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	high := conn.LocalAddr().(*net.UDPAddr).Port
	rules, err := protectionRules([]*guardedLease{{ip: "127.100.1.4", port: 53, uid: "1000", udp: true, listener: &udpSocket{UDPConn: conn}}, {ip: "127.100.1.4", port: 53, uid: "1000"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("ip daddr 127.100.1.4 udp dport 53 dnat ip to 127.100.1.4:%d\n", high),
		fmt.Sprintf("ip daddr 127.100.1.4 udp dport %d meta skuid 1000 accept\n", high),
		fmt.Sprintf("ip daddr 127.100.1.4 udp dport %d socket mark 20546 ct mark set 20546 accept\nip daddr 127.100.1.4 udp dport %[1]d reject\n", high),
		"ip daddr 127.100.1.4 tcp dport 53 meta skuid 1000 accept\n",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("rules lack %q:\n%s", want, rules)
		}
	}
	if strings.Contains(rules, "tcp dport 53 dnat") {
		t.Errorf("the UDP redirect took the TCP port:\n%s", rules)
	}
}
