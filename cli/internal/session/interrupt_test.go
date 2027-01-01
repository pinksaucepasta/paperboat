package session

import "testing"

func TestCtrlCIsFoundInEveryKeyboardMode(t *testing.T) {
	for input, want := range map[string]int{
		"": -1, "abc": -1, "a\x03b": 1, "\x03a\x03": 2,
		"\x1b[99;5u": 0, "ab\x1b[99;5u": 2, "\x1b[99;5:1u": 0, "\x1b[99:67;5u": 0, "\x1b[99;69u": 0, "\x1b[27;5;99~": 0,
		"\x1b[99;5:3u": -1, "\x1b[99;6u": -1, "\x1b[99u": -1, "\x1b[97;5u": -1, "\x1b[27;5;97~": -1,
	} {
		if got := lastInterrupt([]byte(input)); got != want {
			t.Errorf("lastInterrupt(%q) = %d, want %d", input, got, want)
		}
	}
}
