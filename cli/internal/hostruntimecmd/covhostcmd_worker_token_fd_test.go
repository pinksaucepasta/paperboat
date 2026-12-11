//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// TestCovHostCmdReadWorkerTokenFDRefusesInvalidDescriptors: the bounds check in readWorkerTokenFD is
// the only refusal between the --token-fd flag (which admits negative handled elsewhere, and 0/1/2)
// and reading a capability token off whatever descriptor the process inherited. Stdio and
// out-of-range descriptors must be refused before any read, with no token returned.
func TestCovHostCmdReadWorkerTokenFDRefusesInvalidDescriptors(t *testing.T) {
	for _, descriptor := range []int{-1, 0, 1, 2, 17} {
		token, err := readWorkerTokenFD(descriptor)
		if token != nil || err == nil || err.Error() != "invalid worker token descriptor" {
			t.Fatalf("descriptor %d: token=%v err=%v, want refusal before reading", descriptor, token, err)
		}
	}
}

// TestCovHostCmdReadWorkerTokenFDReadsInRangeDescriptor pins the other side of the bounds: a
// descriptor inside 3..16 carrying exactly 32 bytes yields those bytes, and a short payload is
// refused by the delegated size check rather than handed back as a token.
func TestCovHostCmdReadWorkerTokenFDReadsInRangeDescriptor(t *testing.T) {
	want := bytes.Repeat([]byte{0x43}, 32)
	descriptor, reader := covHostCmdPipeTokenFD(t, want)
	got, err := readWorkerTokenFD(descriptor)
	_ = reader.Close() // readRuntimeToken already closed the wrapped descriptor; this close is a no-op guard
	if err != nil {
		t.Fatalf("valid in-range descriptor refused: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("token bytes changed in transit: %v", got)
	}

	descriptor, reader = covHostCmdPipeTokenFD(t, want[:31])
	got, err = readWorkerTokenFD(descriptor)
	_ = reader.Close()
	if got != nil || err == nil || !strings.Contains(err.Error(), "runtime token file has an invalid size") {
		t.Fatalf("short token accepted or wrong error: token=%v err=%v", got, err)
	}
}

// covHostCmdPipeTokenFD writes data to a pipe and returns its read descriptor, which must fall in
// the worker token range for these tests to mean anything.
func covHostCmdPipeTokenFD(t *testing.T, data []byte) (int, *os.File) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	descriptor := int(reader.Fd())
	if descriptor < 3 || descriptor > 16 {
		_ = reader.Close()
		_ = writer.Close()
		t.Skipf("pipe descriptor %d is outside the worker token range", descriptor)
	}
	if _, err := writer.Write(data); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		t.Fatalf("write token pipe: %v", err)
	}
	if err := writer.Close(); err != nil {
		_ = reader.Close()
		t.Fatal(err)
	}
	return descriptor, reader
}
