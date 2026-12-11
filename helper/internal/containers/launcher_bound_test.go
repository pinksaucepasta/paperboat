package containers

import (
	"io"
	"testing"
)

// Guards the 1 MiB Docker output cap: io.Copy must not bypass cappedOutput.Write.
func TestCappedOutputHoldsForIOCopy(t *testing.T) {
	const limit = 1 << 20
	var output cappedOutput
	if _, err := io.Copy(&output, io.LimitReader(zeroReader{}, limit+1)); err != nil {
		t.Fatalf("io.Copy: %v", err)
	}
	if !output.overflow {
		t.Fatal("cappedOutput did not mark output overflow")
	}
	if output.Len() != limit || len(output.Bytes()) != limit {
		t.Fatalf("cappedOutput held %d bytes, want %d", output.Len(), limit)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
