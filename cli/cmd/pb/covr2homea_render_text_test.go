package main

import "testing"

// renderHomeText sanitizes through sanitizeHomeText before the viewer owns
// the terminal; API output must not be able to inject escapes or controls.
func TestCovR2HomeARenderHomeTextStripsTerminalEscapes(t *testing.T) {
	input := "\x1b[31mred\x1b[0m plain\r\n\tindented\x07\x00\x7f end \x1b]8;;https://example.test\x07link\x1b]8;;\x07\x1b[1m café!"
	got := sanitizeHomeText(input)
	want := "red plain\n\tindented end link café!"
	if got != want {
		t.Fatalf("sanitizeHomeText = %q, want %q", got, want)
	}
	for _, r := range got {
		if r == 0x1b || r == 0x7f || r < 32 && r != '\n' && r != '\t' {
			t.Fatalf("control rune %U survived in %q", r, got)
		}
	}
}
