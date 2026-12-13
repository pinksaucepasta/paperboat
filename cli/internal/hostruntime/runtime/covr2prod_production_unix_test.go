//go:build darwin || linux

package runtime

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"golang.org/x/sys/unix"
)

// TestCovR2ProdCleanupProductionManagedSSHRefusesCancelledAndUnknownUser pins the glue in
// cleanupProductionManagedSSH: a cancelled context is reported before any account lookup, and an
// unknown SSH user becomes ErrManagedSSHUnavailable (the service's cleanup_failed health), never
// the raw lookup error. The success path edits the real user's authorized_keys, so it stays out.
func TestCovR2ProdCleanupProductionManagedSSHRefusesCancelledAndUnknownUser(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	registration := runtimeidentity.Registration{SSHUser: "covr2prod-no-such-user"}
	if err := cleanupProductionManagedSSH(cancelled, registration); !errors.Is(err, context.Canceled) || errors.Is(err, ErrManagedSSHUnavailable) {
		t.Fatalf("cancelled context: err=%v, want context.Canceled only (no lookup performed)", err)
	}
	if err := cleanupProductionManagedSSH(context.Background(), registration); !errors.Is(err, ErrManagedSSHUnavailable) || errors.Is(err, context.Canceled) {
		t.Fatalf("unknown user: err=%v, want ErrManagedSSHUnavailable only", err)
	}
}

// TestCovR2ProdInheritedRuntimeListenerRefusalsAndAdoption pins inheritedRuntimeListener: bad and
// out-of-range descriptors, a non-listener descriptor, and a wrong bound address are refused with
// ErrProductionInvalid and no listener, while a descriptor bound to the expected address is
// adopted and accepts connections.
func TestCovR2ProdInheritedRuntimeListenerRefusalsAndAdoption(t *testing.T) {
	original, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = original.Close() }()
	source, err := original.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	address := original.Addr().String()

	t.Run("BadDescriptors", func(t *testing.T) {
		for _, descriptor := range []string{"", "x", "0", "1", "2", "-1", "17"} {
			listener, err := inheritedRuntimeListener(descriptor, address)()
			if listener != nil || !errors.Is(err, ErrProductionInvalid) {
				t.Fatalf("descriptor %q: listener=%v err=%v, want nil + ErrProductionInvalid", descriptor, listener, err)
			}
		}
	})

	// A real listening socket placed at descriptor 17 must still be refused: the bounds check,
	// not FileListener, is what rejects it.
	t.Run("ListenerAtDescriptor17Refuses", func(t *testing.T) {
		descriptor, number := covR2ProdDescriptorWithSource(t, source, 17, 17)
		listener, err := inheritedRuntimeListener(descriptor, address)()
		_ = source
		if listener != nil {
			_ = listener.Close()
		} else {
			_ = unix.Close(number) // the bounds refusal never touched the descriptor
		}
		if listener != nil || !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("listener at descriptor 17: listener=%v err=%v, want nil + ErrProductionInvalid", listener, err)
		}
	})

	t.Run("PipeIsNotListener", func(t *testing.T) {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()
		defer func() { _ = writer.Close() }()
		descriptor, _ := covR2ProdDescriptorWithSource(t, reader, 3, 16)
		listener, err := inheritedRuntimeListener(descriptor, address)()
		_ = reader
		if listener != nil || !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("pipe descriptor: listener=%v err=%v, want nil + ErrProductionInvalid", listener, err)
		}
	})

	t.Run("AdoptsListenerAtMatchingAddress", func(t *testing.T) {
		descriptor, _ := covR2ProdDescriptorWithSource(t, source, 3, 16)
		adopted, err := inheritedRuntimeListener(descriptor, address)()
		_ = source
		if err != nil {
			t.Fatalf("matching address refused: %v", err)
		}
		defer func() { _ = adopted.Close() }()
		if adopted.Addr().String() != address {
			t.Fatalf("adopted address=%s, want %s", adopted.Addr().String(), address)
		}
		tcpListener, ok := adopted.(*net.TCPListener)
		if !ok {
			t.Fatalf("adopted listener is %T, want *net.TCPListener", adopted)
		}
		if err := tcpListener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		connection, err := net.DialTimeout("tcp", address, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = connection.Close() }()
		accepted, err := adopted.Accept()
		if err != nil {
			t.Fatalf("adopted listener did not accept: %v", err)
		}
		_ = accepted.Close()
	})

	t.Run("WrongAddressRefused", func(t *testing.T) {
		descriptor, _ := covR2ProdDescriptorWithSource(t, source, 3, 16)
		listener, err := inheritedRuntimeListener(descriptor, "127.0.0.1:0")()
		_ = source
		if listener != nil {
			_ = listener.Close()
		}
		if listener != nil || !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("wrong address: listener=%v err=%v, want nil + ErrProductionInvalid", listener, err)
		}
	})
}

// covR2ProdDescriptorWithSource claims a free descriptor in [atLeast, atMost] (opening /dev/null
// fills the lowest free numbers first), dup2s source onto it, and returns the descriptor string
// and number. The factory under test closes that number, so the target placeholder is not closed
// here; placeholders below atLeast are closed in cleanup. It skips the (sub)test when the range
// has no free descriptor.
func covR2ProdDescriptorWithSource(t *testing.T, source *os.File, atLeast, atMost int) (string, int) {
	t.Helper()
	var placeholders []int
	t.Cleanup(func() {
		for _, fd := range placeholders {
			_ = unix.Close(fd)
		}
	})
	for {
		fd, err := unix.Open(os.DevNull, unix.O_RDWR|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatalf("claim descriptor: %v", err)
		}
		switch {
		case fd < atLeast:
			placeholders = append(placeholders, fd)
		case fd > atMost:
			_ = unix.Close(fd)
			t.Skipf("no free descriptor in [%d, %d] (lowest free is %d)", atLeast, atMost, fd)
			return "", -1
		default:
			if err := unix.Dup2(int(source.Fd()), fd); err != nil {
				_ = unix.Close(fd)
				t.Fatalf("dup2 onto descriptor %d: %v", fd, err)
			}
			return strconv.Itoa(fd), fd
		}
	}
}

// TestCovR2ProdSafeProductionEnvironmentNameTable pins the enrollment-credential env-name
// validator that guards environ(grantName) and os.Unsetenv(grantName): uppercase letters,
// underscore and (non-leading) digits only.
func TestCovR2ProdSafeProductionEnvironmentNameTable(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"PAPERBOAT_ENROLLMENT_CREDENTIAL", true},
		{"A", true},
		{"Z9_", true},
		{"A1_", true},
		{"_", true},
		{"_1", true},
		{"_9Z", true},
		{"", false},
		{"a", false},
		{"Abc", false},
		{"1", false},
		{"1A", false},
		{"9Z", false},
		{"-A", false},
		{"A-B", false},
		{"A.B", false},
		{"A B", false},
		{"A/B", false},
		{"A=B", false},
		{"A\nB", false},
		{"É", false},
		{"AÉ", false},
	} {
		if got := safeProductionEnvironmentName(tc.value); got != tc.want {
			t.Errorf("safeProductionEnvironmentName(%q)=%v, want %v", tc.value, got, tc.want)
		}
	}
}
