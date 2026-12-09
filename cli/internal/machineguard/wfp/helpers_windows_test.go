//go:build windows

package wfp

import (
	"testing"

	"golang.org/x/sys/windows"
)

// The SIDs here live in Go memory, as the token groups do: SID.SubAuthority* on them was a checkptr fatal under -race.
func TestIsServiceSID(t *testing.T) {
	for text, want := range map[string]bool{
		"S-1-5-80-1-2-3-4-5":   true,
		"S-1-5-80-1-2-3-4-5-6": true,
		"S-1-5-80-1-2-3-4":     false, // 5 subauthorities
		"S-1-5-32-544":         false,
		"S-1-5-21-80-1-2-3-4":  false,
		"S-1-16-8192":          false,
	} {
		sid, err := windows.StringToSid(text)
		if err != nil {
			t.Fatal(err)
		}
		if got := isServiceSID(sid); got != want {
			t.Fatalf("isServiceSID(%s) = %t, want %t", text, got, want)
		}
	}
	if isServiceSID(nil) {
		t.Fatal("a nil SID passed")
	}
}
