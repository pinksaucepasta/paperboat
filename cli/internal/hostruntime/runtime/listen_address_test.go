//go:build darwin || linux || windows

package runtime

import (
	"net"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtimeport"
)

// A second Paperboat on the same loopback (a container with the host's network) held 127.0.0.1:38080, the port every
// hostd used, so the machine being added never came online and `pb login` failed.
func TestHostdListenAddressPassesATakenPortAndIsKept(t *testing.T) {
	root, seed := t.TempDir(), "listen-address-test"
	first, err := chooseListenAddress(root, seed)
	if err != nil {
		t.Fatal(err)
	}
	other, err := net.Listen("tcp4", first)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	second, err := chooseListenAddress(root, seed)
	if err != nil || second == first || !slices.Contains(runtimeport.Candidates(seed), second) {
		t.Fatalf("with %s taken: %q, %v; want another of the account's ports", first, second, err)
	}
	// The next start keeps the address in use even when the first candidate is free again.
	if err := writeWorkerLocal(root, second); err != nil {
		t.Fatal(err)
	}
	_ = other.Close()
	if kept, err := chooseListenAddress(root, seed); err != nil || kept != second {
		t.Fatalf("next start: %q, %v; want %s kept", kept, err, second)
	}
	// An address outside the account's range is not kept.
	if err := writeWorkerLocal(root, "127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	if got, err := chooseListenAddress(root, seed); err != nil || !slices.Contains(runtimeport.Candidates(seed), got) {
		t.Fatalf("recorded foreign port: %q, %v", got, err)
	}
}
