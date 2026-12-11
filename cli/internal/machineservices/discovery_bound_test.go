//go:build darwin

package machineservices

import (
	"errors"
	"io"
	"testing"
)

// Guards the snapshot bound: io.Copy must not bypass boundedBuffer.Write.
func TestBoundedBufferHoldsForIOCopy(t *testing.T) {
	const limit = 16
	output := boundedBuffer{limit: limit}
	_, err := io.Copy(&output, io.LimitReader(zeroReader{}, limit+16))
	if !errors.Is(err, ErrSnapshotTooLarge) {
		t.Fatalf("io.Copy error = %v, want ErrSnapshotTooLarge", err)
	}
	if !errors.Is(output.err, ErrSnapshotTooLarge) {
		t.Fatalf("boundedBuffer.err = %v, want ErrSnapshotTooLarge", output.err)
	}
	if output.Len() > limit || len(output.Bytes()) > limit {
		t.Fatalf("boundedBuffer held %d bytes, over limit %d", output.Len(), limit)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
