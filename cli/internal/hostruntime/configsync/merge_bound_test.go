package configsync

import (
	"errors"
	"io"
	"testing"
)

// Guards the merge output bound: io.Copy must not bypass boundedMergeBuffer.Write.
func TestBoundedMergeBufferHoldsForIOCopy(t *testing.T) {
	const limit = 16
	output := boundedMergeBuffer{limit: limit}
	_, err := io.Copy(&output, io.LimitReader(zeroReader{}, limit+16))
	if !errors.Is(err, ErrTextMergeConflict) {
		t.Fatalf("io.Copy error = %v, want ErrTextMergeConflict", err)
	}
	if got := len(output.Bytes()); got > limit {
		t.Fatalf("boundedMergeBuffer held %d bytes, over limit %d", got, limit)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
