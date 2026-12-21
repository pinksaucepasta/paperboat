//go:build linux || darwin

package main

import (
	"slices"
	"testing"
)

// On macOS an update opens a new instance of the bundle; an exec in place hung the app (the new image never ran its
// event loop).
func TestRelaunchArgs(t *testing.T) {
	got := relaunchArgs("darwin", "/Applications/Paperboat.app/Contents/MacOS/Paperboat")
	want := []string{"/usr/bin/open", "-n", "-g", "-a", "/Applications/Paperboat.app", "--args", "-updated"}
	if !slices.Equal(got, want) {
		t.Fatalf("darwin relaunch = %q, want %q", got, want)
	}
	got = relaunchArgs("linux", "/usr/local/lib/paperboat/pb-tray")
	if want := []string{"/usr/local/lib/paperboat/pb-tray", "-updated"}; !slices.Equal(got, want) {
		t.Fatalf("linux relaunch = %q, want %q", got, want)
	}
}
