package diagnostics

import (
	"errors"
	"io"
	"testing"
)

// Guards MaximumBundleBytes: io.Copy must not bypass boundedBundleBuffer.Write.
func TestBoundedBundleBufferHoldsForIOCopy(t *testing.T) {
	var output boundedBundleBuffer
	_, err := io.Copy(&output, io.LimitReader(zeroReader{}, MaximumBundleBytes+1))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("io.Copy error = %v, want ErrInvalid", err)
	}
	if !errors.Is(output.err, ErrInvalid) {
		t.Fatalf("boundedBundleBuffer.err = %v, want ErrInvalid", output.err)
	}
	if output.Len() > MaximumBundleBytes || len(output.Bytes()) > MaximumBundleBytes {
		t.Fatalf("boundedBundleBuffer held %d bytes, over limit %d", output.Len(), MaximumBundleBytes)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
