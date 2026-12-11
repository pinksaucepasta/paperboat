//go:build !darwin && !windows

package rootupdate

import (
	"bytes"
	"testing"
)

// tailBuffer keeps only the last maxCandidateRead bytes journalctl printed:
// the recorded failure output stays bounded no matter how much the failed
// candidate wrote, and it is the newest output that survives.
func TestCovRootUpATailBufferKeepsLastBytes(t *testing.T) {
	stream := make([]byte, 50000)
	for i := range stream {
		stream[i] = byte('A' + i%26)
	}

	// Fed in uneven chunks well past the bound: every write reports its full
	// length and the buffer never holds more than the last maxCandidateRead.
	buffer := &tailBuffer{}
	if n, err := buffer.Write(nil); err != nil || n != 0 || len(buffer.data) != 0 {
		t.Fatalf("empty write: n=%d err=%v buffered=%d", n, err, len(buffer.data))
	}
	pos := 0
	for _, size := range []int{1, 4096, 8192, 20000} {
		chunk := stream[pos : pos+size]
		if n, err := buffer.Write(chunk); err != nil || n != len(chunk) {
			t.Fatalf("write of %d bytes: n=%d err=%v", len(chunk), n, err)
		}
		if len(buffer.data) > maxCandidateRead {
			t.Fatalf("buffered %d bytes, want at most %d", len(buffer.data), maxCandidateRead)
		}
		pos += size
	}
	if n, err := buffer.Write(stream[pos:]); err != nil || n != len(stream)-pos {
		t.Fatalf("final write: n=%d err=%v", n, err)
	}
	if len(buffer.data) != maxCandidateRead || !bytes.Equal(buffer.data, stream[len(stream)-maxCandidateRead:]) {
		t.Fatalf("buffered tail = %d bytes, want exactly the last %d bytes of the stream", len(buffer.data), maxCandidateRead)
	}

	// One oversize write, then a small write after the trim: the tail shifts
	// by the new bytes, keeping the newest content at the end.
	single := &tailBuffer{}
	big := stream[:maxCandidateRead+12345]
	if n, err := single.Write(big); err != nil || n != len(big) {
		t.Fatalf("oversize write: n=%d err=%v", n, err)
	}
	if !bytes.Equal(single.data, big[len(big)-maxCandidateRead:]) {
		t.Fatalf("oversize write kept %d bytes, want its last %d", len(single.data), maxCandidateRead)
	}
	if n, err := single.Write([]byte("END")); err != nil || n != 3 {
		t.Fatalf("write after trim: n=%d err=%v", n, err)
	}
	want := append([]byte{}, big[len(big)-maxCandidateRead:]...)
	want = append(want, "END"...)
	want = want[len(want)-maxCandidateRead:]
	if !bytes.Equal(single.data, want) {
		t.Fatalf("tail after post-trim write = %d bytes, want the last %d bytes ending END", len(single.data), maxCandidateRead)
	}
}
