//go:build linux || darwin

package adminapi

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ospeer"
)

// shortTemp keeps socket paths under the 104-byte macOS limit.
func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pba")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func serveForTest(t *testing.T, role func(net.Conn) (Role, error), sup Supervisor) string {
	t.Helper()
	path := filepath.Join(shortTemp(t), "a.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	previousPeer, previousDial := connPeer, dialAdmin
	connPeer = func(conn net.Conn) (peer, error) {
		r, err := role(conn)
		return as(r), err
	}
	dialAdmin = func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", path)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, sup) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
		connPeer, dialAdmin = previousPeer, previousDial
	})
	return path
}

func TestCallRoundTripAndRoleRefusal(t *testing.T) {
	sup := &fakeSupervisor{}
	serveForTest(t, func(net.Conn) (Role, error) { return RoleUser, nil }, sup)
	if _, err := Call(context.Background(), Request{Op: OpOffline}); err != nil {
		t.Fatalf("offline as user: %v", err)
	}
	_, err := Call(context.Background(), Request{Op: OpUninstall})
	var roleErr *RoleError
	if !errors.As(err, &roleErr) || roleErr.Need != RoleAdmin || roleErr.LoginUser != "alice" {
		t.Fatalf("uninstall as user: want RoleError admin, got %v", err)
	}
	if got := sup.called(); len(got) != 1 || got[0] != OpOffline {
		t.Fatalf("supervisor calls: %v", got)
	}
}

// The role is decided before the request is read: an unverifiable peer is dropped and its request never reaches
// the supervisor.
func TestUnverifiedPeerIsDroppedBeforeTheBody(t *testing.T) {
	sup := &fakeSupervisor{}
	roleAsked := make(chan struct{}, 1)
	path := serveForTest(t, func(net.Conn) (Role, error) {
		roleAsked <- struct{}{}
		return RoleOther, ospeer.ErrUnverified
	}, sup)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case <-roleAsked: // asked with no byte sent yet
	case <-time.After(5 * time.Second):
		t.Fatal("role not checked before the request was sent")
	}
	_, _ = conn.Write([]byte(`{"op":"status"}`))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if data, _ := io.ReadAll(conn); len(data) != 0 {
		t.Fatalf("unverified peer got an answer: %q", data)
	}
	if len(sup.called()) != 0 {
		t.Fatalf("supervisor called for an unverified peer: %v", sup.called())
	}
}

func TestOversizedRequestOverTheSocketIsRefused(t *testing.T) {
	sup := &fakeSupervisor{}
	path := serveForTest(t, func(net.Conn) (Role, error) { return RoleAdmin, nil }, sup)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	go func() {
		_, _ = conn.Write([]byte(`{"op":"status","args":"` + strings.Repeat("a", MaxMessage+10) + `"}`))
	}()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var response Response
	if err := readMessage(conn, &response, MaxMessage); err != nil {
		t.Fatalf("read answer: %v", err)
	}
	if response.OK || response.Code != CodeBadRequest || len(sup.called()) != 0 {
		t.Fatalf("oversized request: got %+v calls %v", response, sup.called())
	}
}

// A signed CA set over 64 KiB is read for the login user, but any other peer is held to 64 KiB.
func TestOnlyTheLoginUserMaySendALargeRequest(t *testing.T) {
	body := `{"op":"ssh-authorized-keys","args":{"signed":"` + strings.Repeat("a", 100<<10) + `"}}`
	for role, wantOK := range map[Role]bool{RoleUser: true, RoleOther: false} {
		sup := &fakeSupervisor{}
		path := serveForTest(t, func(net.Conn) (Role, error) { return role, nil }, sup)
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = conn.Write([]byte(body)) }()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var response Response
		err = readMessage(conn, &response, MaxMessage)
		conn.Close()
		if err != nil || response.OK != wantOK || !wantOK && response.Code != CodeBadRequest {
			t.Fatalf("%s: %+v %v", role, response, err)
		}
	}
}

// A slow operation does not keep its large-request slot: more large requests than there are slots all reach the
// supervisor while the first ones still run.
func TestALargeRequestFreesItsSlotOnceRead(t *testing.T) {
	body := `{"op":"ssh-authorized-keys","args":{"signed":"` + strings.Repeat("a", 100<<10) + `"}}`
	sup := &fakeSupervisor{hold: make(chan struct{})}
	path := serveForTest(t, func(net.Conn) (Role, error) { return RoleUser, nil }, sup)
	want := cap(requestSlots[RoleUser]) + 1
	responses := make(chan error, want)
	for range want {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		go func() {
			_, _ = conn.Write([]byte(body))
			_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
			var response Response
			err := readMessage(conn, &response, MaxMessage)
			if err == nil && !response.OK {
				err = errors.New(response.Error)
			}
			responses <- err
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(sup.called()) < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	calls := len(sup.called())
	close(sup.hold)
	for range want {
		if err := <-responses; err != nil {
			t.Errorf("large request: %v", err)
		}
	}
	if calls != want {
		t.Fatalf("%d of %d large requests reached the supervisor while the others ran", calls, want)
	}
}

// A role with every slot taken is told the service is busy (never read at a smaller limit), and the other roles keep
// their own slots: a stalled login user cannot keep an administrator out, nor the reverse.
func TestEachRoleWaitsForItsOwnSlots(t *testing.T) {
	previous := slotWait
	slotWait = 200 * time.Millisecond
	t.Cleanup(func() { slotWait = previous })
	path := serveForTest(t, func(conn net.Conn) (Role, error) {
		buffer := make([]byte, 1)
		_, _ = conn.Read(buffer) // the test's first byte names the role
		return map[byte]Role{'u': RoleUser, 'a': RoleAdmin, 'o': RoleOther}[buffer[0]], nil
	}, &fakeSupervisor{})
	dial := func(role byte) net.Conn {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_, _ = conn.Write([]byte{role})
		return conn
	}
	call := func(role byte) Response {
		conn := dial(role)
		_, _ = conn.Write([]byte(`{"op":"status"}`))
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var response Response
		if err := readMessage(conn, &response, MaxMessage); err != nil {
			t.Fatalf("%c: %v", role, err)
		}
		return response
	}
	for range cap(requestSlots[RoleUser]) {
		dial('u') // holds a user slot: sends no request
	}
	time.Sleep(50 * time.Millisecond)
	if response := call('a'); !response.OK {
		t.Fatalf("an administrator behind stalled user requests: %+v", response)
	}
	if response := call('u'); response.Code != CodeUnavailable {
		t.Fatalf("a user request with every user slot taken: %+v", response)
	}
	for range cap(otherRequests) {
		dial('o')
	}
	time.Sleep(50 * time.Millisecond)
	if response := call('o'); response.Code != CodeUnavailable {
		t.Fatalf("another account's connection over the bound: %+v", response)
	}
	if response := call('a'); !response.OK {
		t.Fatalf("an administrator behind other accounts' connections: %+v", response)
	}
}

func TestCallWithNoServiceIsUnavailable(t *testing.T) {
	previous := dialAdmin
	t.Cleanup(func() { dialAdmin = previous })
	missing := filepath.Join(shortTemp(t), "none.sock")
	dialAdmin = func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "unix", missing)
		if err != nil {
			return nil, errors.Join(ErrUnavailable, err)
		}
		return conn, nil
	}
	if _, err := Call(context.Background(), Request{Op: OpStatus}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
}

// In these tests the process is the trusted owner through user mode (it cannot be root on a pool runner).
func trustSelf(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		return
	}
	t.Setenv(usermode.Env, "1")
}

func TestListenRemovesOnlyAStaleTrustedSocket(t *testing.T) {
	trustSelf(t)
	dir := shortTemp(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "admin.sock")
	// A dead socket left by a crashed service is replaced.
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	listener, err := listenUnixAt(dir, path)
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o666 {
		t.Fatalf("socket mode: %v %v", info, err)
	}
	// A live service is never displaced.
	if _, err := listenUnixAt(dir, path); !errors.Is(err, ErrAlreadyServing) {
		t.Fatalf("live socket: want ErrAlreadyServing, got %v", err)
	}
	listener.Close()

	// A regular file or a link at the socket path is refused and left alone.
	other := filepath.Join(dir, "file.sock")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenUnixAt(dir, other); !errors.Is(err, ErrUnsafeRunDir) {
		t.Fatalf("regular file: want ErrUnsafeRunDir, got %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("regular file was removed: %v", err)
	}
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if _, err := listenUnixAt(dir, link); !errors.Is(err, ErrUnsafeRunDir) {
		t.Fatalf("symlink: want ErrUnsafeRunDir, got %v", err)
	}
}

func TestListenRefusesAWritableRunDir(t *testing.T) {
	trustSelf(t)
	dir := shortTemp(t)
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := listenUnixAt(dir, filepath.Join(dir, "admin.sock")); !errors.Is(err, ErrUnsafeRunDir) {
		t.Fatalf("world-writable run dir: want ErrUnsafeRunDir, got %v", err)
	}
}

func TestRoleForUID(t *testing.T) {
	previousUID := installUID
	t.Cleanup(func() { installUID = previousUID })
	reads := 0
	installUID = func() (int, error) { reads++; return 501, nil }
	t.Setenv(usermode.Env, "")
	// 80 is the macOS admin group's typical member range: no group membership makes an account admin.
	cases := map[int]Role{0: RoleAdmin, 501: RoleUser, 502: RoleOther, 80: RoleOther}
	for uid, want := range cases {
		reads = 0
		got, loginUser := roleForUID(uid)
		if got != want || loginUser != (uid == 501) {
			t.Errorf("uid %d: want %s, got %s (login user %v)", uid, want, got, loginUser)
		}
		if reads != 1 {
			t.Errorf("uid %d: the install record was read %d times, want once per call", uid, reads)
		}
	}
	// No install record: nobody but root/admin is the user.
	installUID = func() (int, error) { return -1, errors.New("not installed") }
	if got, loginUser := roleForUID(501); got != RoleOther || loginUser {
		t.Errorf("no record: want other, got %s", got)
	}
	// User mode: the service's own account is admin (and so also the login user).
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
		if got, loginUser := roleForUID(os.Geteuid()); got != RoleAdmin || !loginUser {
			t.Errorf("user mode own uid: want admin, got %s", got)
		}
	}
}

// The client refuses a socket that root does not serve before sending anything.
func TestClientVerifiesTheServerBeforeSending(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root every test socket is root's")
	}
	dir := shortTemp(t)
	path := filepath.Join(dir, "admin.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan int, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buffer := make([]byte, 64)
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		n, _ := conn.Read(buffer)
		received <- n
	}()
	t.Setenv(usermode.Env, "")
	if _, err := dialVerified(context.Background(), path); !errors.Is(err, ErrUntrustedServer) {
		t.Fatalf("socket owned by an ordinary account: want ErrUntrustedServer, got %v", err)
	}
	// In user mode the service is this account: trusted.
	t.Setenv(usermode.Env, "1")
	conn, err := dialVerified(context.Background(), path)
	if err != nil {
		t.Fatalf("user mode: %v", err)
	}
	conn.Close()
	if _, err := dialVerified(context.Background(), filepath.Join(dir, "missing.sock")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing socket: want ErrUnavailable, got %v", err)
	}
}
