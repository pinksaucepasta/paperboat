package rootupdate

import (
	"strings"
	"testing"
)

func TestCovRootUpCLimitedBufferCapsAt4KiB(t *testing.T) {
	var buf limitedBuffer
	chunks := []string{
		strings.Repeat("a", 3000),
		strings.Repeat("b", 3000),
		strings.Repeat("c", 100),
	}
	for i, chunk := range chunks {
		n, err := buf.Write([]byte(chunk))
		if err != nil {
			t.Fatalf("chunk %d: Write returned error %v", i, err)
		}
		if n != len(chunk) {
			t.Errorf("chunk %d: Write returned n=%d, want len(p)=%d so the exec copy never short-writes", i, n, len(chunk))
		}
	}
	if buf.buf.Len() != 4096 {
		t.Fatalf("buffered length = %d, want the 4 KiB cap", buf.buf.Len())
	}
	want := strings.Repeat("a", 3000) + strings.Repeat("b", 1096)
	if got := buf.buf.String(); got != want {
		t.Errorf("buffered content differs from the first 4 KiB written: len=%d, want %d", len(got), len(want))
	}

	var exact limitedBuffer
	if n, err := exact.Write([]byte(strings.Repeat("x", 4096))); err != nil || n != 4096 {
		t.Fatalf("exact-cap Write = %d, %v; want 4096, nil", n, err)
	}
	if exact.buf.Len() != 4096 {
		t.Fatalf("exact-cap buffered length = %d, want 4096", exact.buf.Len())
	}
	if n, err := exact.Write([]byte("y")); err != nil || n != 1 {
		t.Fatalf("post-cap Write = %d, %v; want 1, nil (discarded bytes still count as written)", n, err)
	}
	if n, err := exact.Write(nil); err != nil || n != 0 {
		t.Fatalf("empty Write = %d, %v; want 0, nil", n, err)
	}
	if exact.buf.Len() != 4096 {
		t.Fatalf("post-cap buffered length = %d, want 4096", exact.buf.Len())
	}
	if got := exact.buf.String(); got != strings.Repeat("x", 4096) {
		t.Errorf("post-cap writes changed the buffered content: len=%d, want 4096 x-bytes", len(got))
	}
}
