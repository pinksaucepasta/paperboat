//go:build darwin || linux || windows

package runtime

import (
	"bufio"
	"net"
	"strings"
	"testing"
)

// paperboatd's owner checks (PairingOwner, AccountOf) go through the proxy of the service's own environment: on a
// proxy-only network the machine-scope setting an administrator made is used, so pairing and pb ssh trust work.
func TestOwnerChecksUseTheServicesProxy(t *testing.T) {
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	requests := make(chan string, 4)
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			requests <- strings.TrimSpace(line)
			_, _ = conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			conn.Close()
		}
	}()
	t.Setenv("PAPERBOAT_HTTPS_PROXY", "http://"+proxy.Addr().String())
	if _, err := PairingOwner(t.Context(), "https://control.example.test", "pbe_token"); err == nil {
		t.Fatal("a statement was accepted through a proxy that answers nothing")
	}
	if _, err := AccountOf(t.Context(), "https://control.example.test", "at_token"); err == nil {
		t.Fatal("an account was read through a proxy that answers nothing")
	}
	for _, want := range []string{"PairingOwner", "AccountOf"} {
		select {
		case line := <-requests:
			if !strings.HasPrefix(line, "CONNECT control.example.test:443 ") {
				t.Fatalf("%s: proxy saw %q", want, line)
			}
		default:
			t.Fatalf("%s did not go through the service's proxy", want)
		}
	}
}
