//go:build unix

package identity

import (
	"os"
	"testing"
)

// Root editing the foreground daemon's state must leave files owned by the state root's owner (the runtime user).
func TestKeepRootOwnerWritesAsStateRootOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a caller that does not own /")
	}
	kept := (&Store{config: Config{StateRoot: "/", KeepRootOwner: true}}).writeOptions()
	if kept.OwnerUID != 0 || kept.OwnerGID != 0 || kept.Mode != 0o600 {
		t.Fatalf("KeepRootOwner options = %+v; want owner 0:0 (the owner of /), mode 0600", kept)
	}
	plain := (&Store{config: Config{StateRoot: "/"}}).writeOptions()
	if plain.OwnerUID != os.Geteuid() || plain.OwnerGID != os.Getegid() {
		t.Fatalf("default options = %+v; want the caller", plain)
	}
}
