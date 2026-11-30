package candidateoutput

import (
	"fmt"
	"strings"
	"testing"
)

func TestRecordKeepsBoundedPrintableTail(t *testing.T) {
	var raw strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&raw, "line %d\x1b\n", i)
	}
	raw.WriteString("panic: hostd could not open its socket\n")
	root := t.TempDir()
	if err := Record(root, []byte(raw.String())); err != nil {
		t.Fatal(err)
	}
	got := Read(root)
	lines := strings.Split(got, "\n")
	if len(lines) != maxCandidateOutputLines || len(got) > maxCandidateOutputBytes {
		t.Fatalf("%d lines, %d bytes", len(lines), len(got))
	}
	if lines[len(lines)-1] != "panic: hostd could not open its socket" || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("tail = %q", got)
	}
}

func TestReadWithoutRecordIsEmpty(t *testing.T) {
	if got := Read(t.TempDir()); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestTailBoundsOneLongLine(t *testing.T) {
	if got := Tail([]byte(strings.Repeat("x", 3*maxCandidateOutputBytes))); len(got) != maxCandidateOutputBytes {
		t.Fatalf("len %d", len(got))
	}
}
