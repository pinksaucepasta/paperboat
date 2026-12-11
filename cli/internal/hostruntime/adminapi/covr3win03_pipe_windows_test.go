//go:build windows

package adminapi

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// covR3win03DialLivePipe accepts on listener from a goroutine (closing the test-process side
// of the connection when the client hangs up) and dials name the way dialAdmin does.
func covR3win03DialLivePipe(t *testing.T, listener net.Listener, name string) net.Conn {
	t.Helper()
	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		accepted <- err
		if err == nil {
			defer conn.Close()
			_, _ = conn.Read(make([]byte, 1))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := winio.DialPipeAccessImpLevel(ctx, name, clientAccess, winio.PipeImpLevelIdentification)
	if err != nil {
		t.Fatalf("dial: %v (accept: %v)", err, <-accepted)
	}
	return conn
}

func covR3win03CurrentUserSID(t *testing.T) *windows.SID {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid
}

// verifyAdminPipe read off a real connection: a connection with no handle is refused, and a
// pipe owned by this test process's account (not SYSTEM or Administrators) is refused as not
// the Paperboat service's. The pass case needs a pipe owned by SYSTEM, which only a SYSTEM
// test process (paperboatd itself) can create.
func TestCovR3Win03VerifyAdminPipeOnWindows(t *testing.T) {
	t.Run("connection without a handle", func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		if err := verifyAdminPipe(client); err == nil || !strings.Contains(err.Error(), "no handle") {
			t.Fatalf("verifyAdminPipe = %v, want the no-handle refusal", err)
		}
	})

	t.Run("pipe owned by the test user", func(t *testing.T) {
		name := testPipeName(t)
		sid := covR3win03CurrentUserSID(t)
		// Served by this (non-SYSTEM) test process; it may add instances whether or not it runs elevated.
		listener, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;" + sid.String() + ")"})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		conn := covR3win03DialLivePipe(t, listener, name)
		defer conn.Close()
		if err := verifyAdminPipe(conn); err == nil || !strings.Contains(err.Error(), "not by the Paperboat service") {
			t.Fatalf("verifyAdminPipe = %v, want refusal of a pipe not owned by the Paperboat service", err)
		}
	})

	t.Run("pipe owned by SYSTEM passes", func(t *testing.T) {
		sid := covR3win03CurrentUserSID(t)
		if !sid.Equals(systemSID) {
			t.Skip("needs a SYSTEM test process: only paperboatd owns the admin pipe as SYSTEM")
		}
		name := testPipeName(t)
		listener, err := listenPipe(name)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		conn := covR3win03DialLivePipe(t, listener, name)
		defer conn.Close()
		if err := verifyAdminPipe(conn); err != nil {
			t.Fatalf("verifyAdminPipe = %v, want nil for the SYSTEM-owned admin pipe", err)
		}
	})
}
