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
	dial := func(local net.Addr, wait time.Duration) (client, accepted net.Conn, err error) {
		dialer := net.Dialer{LocalAddr: local}
		for deadline := time.Now().Add(wait); ; time.Sleep(5 * time.Millisecond) {
			if client, err = dialer.Dial("tcp4", listener.Addr().String()); err == nil || !portInUse(err) || time.Now().After(deadline) {
				break
			}
		}
		if err != nil {
			return nil, nil, err
		}
		if accepted, err = listener.Accept(); err != nil {
			_ = client.Close()
			return nil, nil, err
		}
		return client, accepted, nil
	}
	const attempts = 20
	var lastErr error
	for range attempts {
		client, dead, err := dial(nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := attributedToSelf(dead); err != nil {
			_ = client.Close()
			_ = dead.Close()
			t.Fatalf("the live client was refused: %v", err)
		}
		if _, err := client.Write([]byte("GET / HTTP/1.1\r\n\r\n")); err != nil {
			_ = client.Close()
			_ = dead.Close()
			t.Fatal(err)
		}
		reusedAddr := client.LocalAddr()
		_ = client.(*net.TCPConn).SetLinger(0)
		_ = client.Close()
		client, live, err := dial(reusedAddr, 200*time.Millisecond)
		if err != nil {
			_ = dead.Close()
			if portInUse(err) {
				lastErr = err
				continue
			}
			t.Fatal(err)
		}
		defer dead.Close()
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
		return
	}
	t.Fatalf("could not reuse a freed local port in %d attempts: %v", attempts, lastErr)
}
