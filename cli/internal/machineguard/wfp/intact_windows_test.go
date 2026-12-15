//go:build windows

package wfp

import (
	"context"
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// Intact reads the sublayer without changing it: true right after Apply, false once another program removed the
// filters, and true again after the next Apply. Uses its own sublayer, so an installed guard is not touched.
func TestIntactNoticesRemovedFilters(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires elevated native WFP access")
	}
	prior := sublayerKey
	sublayerKey = guidFor(fmt.Sprintf("paperboat-intact-test-%d", os.Getpid()))
	t.Cleanup(func() {
		if err := Remove(context.Background()); err != nil {
			t.Error(err)
		}
		sublayerKey = prior
		appliedMu.Lock()
		applied = nil
		appliedMu.Unlock()
	})
	ctx := context.Background()
	check := func(want bool) {
		t.Helper()
		if intact, err := Intact(ctx); err != nil || intact != want {
			t.Fatalf("Intact = %v, %v; want %v", intact, err, want)
		}
	}
	if err := Apply(nil, "127.100.0.0/16"); err != nil {
		t.Fatal(err)
	}
	check(true)
	check(true)                         // a read changes nothing
	if err := Remove(ctx); err != nil { // another program deletes the sublayer and its filters
		t.Fatal(err)
	}
	check(false)
	if err := Apply(nil, "127.100.0.0/16"); err != nil {
		t.Fatal(err)
	}
	check(true)
}
