//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"net"
	"testing"
	"time"
)

// A client sends, resets and is gone; this user's program then connects from the port it freed. Its live socket has the
// dead connection's ports, but the dead connection's bytes are not this user's: it is refused, the live one is not.
func TestAReusedPortDoesNotVouchForAResetConnection(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dial := func(local net.Addr) (client, accepted net.Conn) {
		dialer := net.Dialer{LocalAddr: local}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if client, err = dialer.Dial("tcp4", listener.Addr().String()); err == nil || time.Now().After(deadline) {
				break
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		if accepted, err = listener.Accept(); err != nil {
			t.Fatal(err)
		}
		return client, accepted
	}
	client, dead := dial(nil)
	defer dead.Close()
	if err := attributedToSelf(dead); err != nil {
		t.Fatalf("the live client was refused: %v", err)
	}
	if _, err := client.Write([]byte("GET / HTTP/1.1\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	_ = client.(*net.TCPConn).SetLinger(0)
	_ = client.Close()
	client, live := dial(client.LocalAddr())
	defer client.Close()
	defer live.Close()
	if live.RemoteAddr().String() != dead.RemoteAddr().String() {
		t.Fatalf("the port was not reused: %v, %v", live.RemoteAddr(), dead.RemoteAddr())
	}
	if err := attributedToSelf(dead); !errors.Is(err, ErrAttribution) {
		t.Fatalf("a reset connection was given to the user who reused its port: %v", err)
	}
	if err := attributedToSelf(live); err != nil {
		t.Fatalf("the live client on the reused port was refused: %v", err)
	}
}
