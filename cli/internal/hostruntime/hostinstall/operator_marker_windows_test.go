package hostinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsOperatorMarkerBodyHoldsOnlyTheAccount(t *testing.T) {
	body, err := windowsOperatorMarkerBody(`PC\alice`)
	if err != nil || string(body) != `{"account":"PC\\alice"}` {
		t.Fatalf("body=%s err=%v", body, err)
	}
	for _, bad := range []string{"", "a\nb", strings.Repeat("x", 257)} {
		if _, err := windowsOperatorMarkerBody(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestWindowsOperatorMarkerDACL(t *testing.T) {
	descriptor, err := windows.SecurityDescriptorFromString("O:SY" + windowsOperatorMarkerDACL)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("DACL must not inherit: control=%#x err=%v", control, err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]windows.ACCESS_MASK{"S-1-5-18": windows.ACCESS_MASK(0x1f01ff), "S-1-5-32-544": windows.ACCESS_MASK(0x1f01ff), "S-1-5-32-545": windows.FILE_GENERIC_READ}
	if int(dacl.AceCount) != len(want) {
		t.Fatalf("ACE count %d", dacl.AceCount)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafePointer(&ace.SidStart)).String()
		if mask, ok := want[sid]; !ok || ace.Mask != mask || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("ACE %d: sid=%s mask=%#x type=%d", i, sid, ace.Mask, ace.Header.AceType)
		}
	}
}

func unsafePointer(p *uint32) unsafe.Pointer { return unsafe.Pointer(p) }

// An account Windows cannot name must not fail the install, and must not leave the previous owner's name behind.
func TestWindowsOperatorMarkerIsDroppedForAnAccountWithNoName(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "operator.json")
	if err := os.WriteFile(stale, []byte(`{"account":"previous"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeWindowsOperatorMarker(root, "S-1-5-21-1-2-3-4"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale marker left: %v", err)
	}
}
