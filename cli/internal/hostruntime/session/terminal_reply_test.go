package session

import "testing"

func TestAnswersOfATerminalAreNotTyping(t *testing.T) {
	for _, answer := range []string{
		"\x1b[?1;2c", "\x1b[>0;276;0c", "\x1b[?62;22;52c", // device attributes
		"\x1bP>|libghostty\x1b\\", "\x1bP!|00000000\x1b\\", // version
		"\x1b[?0u", "\x1b[?2026;2$y", "\x1b[4;1$y", // keyboard and modes
		"\x1b[0n", "\x1b[12;40R", "\x1b[?12;40;1R", "\x1b[?997;1n", // status, cursor, dark or light
		"\x1b]11;rgb:1212/1212/1212\x1b\\", "\x1b]4;1;rgb:ff/00/00\x07", // colours
		"\x1b[6;18;8t", "\x1b[8;43;130t", "\x1b[48;43;130;774;1040t", // sizes
		"\x1b_Gi=1;OK\x1b\\",                 // images
		"\x1b[O",                             // the window lost focus
		"\x1b[?0u\x1b[?2026;2$y\x1b[?62;22c", // several at once
	} {
		if typed([]byte(answer)) {
			t.Errorf("%q counts as typing", answer)
		}
	}
	for _, input := range []string{
		"a", "\r", "\x03", "\x1b", "\x1b\x1b", "\x1b[A", "\x1bOP", "\x1b[1;5C", "\x1b[3~", "\x1b[97;5u", "\x1b]", "\x1bP", "\x1bc",
		"\x1b[I", "\x1b[<0;10;5M", "\x1b[200~\x1b[?1;2c\x1b[201~", "\x1b[?1;2cls", "ls\x1b[?1;2c",
	} {
		if !typed([]byte(input)) {
			t.Errorf("%q does not count as typing", input)
		}
	}
}

func TestAnswerKindOfWhatNobodyAsked(t *testing.T) {
	for answer, want := range map[string]string{
		"\x1b[O": "", "\x1b[?997;1n": "", "\x1b[48;43;130;774;1040t": "", "\x1b_Gi=1;OK\x1b\\": "", // sent without a question
		"\x1bP\a": "", "\x1bP1\a": "", "\x1b]\a": "]\a", // malformed
		"\x1b[?2026;2$y": "?2026y", "\x1b[4;1$y": "4y", "\x1b[6;18;8t": "6t", "\x1b[?0u": "?u", "\x1b[>0;276;0c": ">c",
		"\x1b]4;1;rgb:ff/00/00\a": "]4;1", "\x1bP>|libghostty\x1b\\": ">|", "\x1bP1$r0m\x1b\\": "$r", "\x1bP0+r\x1b\\": "+r",
	} {
		if got := answerKind(answer); got != want {
			t.Errorf("answerKind(%q) = %q, want %q", answer, got, want)
		}
	}
}
