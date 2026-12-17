package hostruntimecmd

import (
	"bytes"
	"testing"
)

// Both platforms' hostd end their start with announceHostdReady: the ready line, then the host child's Ready hook.
func TestAnnounceHostdReadyCallsTheHook(t *testing.T) {
	var output bytes.Buffer
	called := false
	if err := announceHostdReady(&output, func() { called = output.String() == "pb daemon hostd ready\n" }); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatalf("Ready not called after the ready line (output %q)", output.String())
	}
	if err := announceHostdReady(&output, nil); err != nil {
		t.Fatal(err)
	}
}
