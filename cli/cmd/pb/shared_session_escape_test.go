package main

import (
	"bytes"
	"testing"
)

// The way out of a joined terminal works without the paste handling that pb connect puts behind it.
func TestAJoinedTerminalHasTheEscapesOfConnect(t *testing.T) {
	var sent bytes.Buffer
	left, again := 0, 0
	input := sharedInputSink{&escapeInput{out: &sent, reconnect: func() { again++ }, disconnect: func() { left++ }, lineStart: true}}
	for _, typed := range []string{"ls\r", "~~x\r", "~r", "~."} {
		if _, err := input.Write([]byte(typed)); err != nil {
			t.Fatal(err)
		}
	}
	if sent.String() != "ls\r~x\r" || left != 1 || again != 1 {
		t.Fatalf("sent %q, left %d times, reconnected %d times", sent.String(), left, again)
	}
}
