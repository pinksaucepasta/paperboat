package session

import (
	"bytes"
	"strconv"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// extendedCtrlC is a pressed c with its modifiers, as a terminal sends it once a program asked for extended keys.
var extendedCtrlC = lazyre.New(`\x1b\[(?:99(?::\d*)*;(\d+)(?::[12])?(?:;[\d:]*)?u|27;(\d+);99~)`)

// lastInterrupt is where the last Ctrl-C in input starts, or -1.
func lastInterrupt(input []byte) int {
	last := bytes.LastIndexByte(input, 3)
	if !bytes.Contains(input, []byte("\x1b[")) {
		return last
	}
	text := string(input)
	for at := 0; ; {
		match := extendedCtrlC.FindStringSubmatchIndex(text[at:])
		if match == nil {
			return last
		}
		modifiers, _ := strconv.Atoi(text[at+max(match[2], match[4]) : at+max(match[3], match[5])])
		const ctrl, locks = 4, 64 | 128
		if (modifiers-1)&^locks == ctrl {
			last = max(last, at+match[0])
		}
		at += match[1]
	}
}
