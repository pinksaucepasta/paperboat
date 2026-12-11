package procdiag

import (
	"io"
	"testing"
)

// Guards the profile cap: io.Copy must not bypass cappedBuffer.Write.
func TestCappedBufferHoldsForIOCopy(t *testing.T) {
	const limit = 16
	output := cappedBuffer{limit: limit}
	if _, err := io.Copy(&output, io.LimitReader(zeroReader{}, limit+16)); err != nil {
		t.Fatalf("io.Copy: %v", err)
	}
	if !output.truncated {
		t.Fatal("cappedBuffer did not mark output truncated")
	}
	if got := len(output.Bytes()); got != limit {
		t.Fatalf("cappedBuffer held %d bytes, want first %d bytes", got, limit)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
