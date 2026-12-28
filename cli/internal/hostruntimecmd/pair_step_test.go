package hostruntimecmd

import (
	"bytes"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/selector"
)

func TestPairStepOffATerminalPrintsPlainLinesAndStillWaiting(t *testing.T) {
	var out bytes.Buffer
	step := newPairStepFor(&out, "Waiting for the machine services...", false)
	step.every = 30 * time.Millisecond
	step.spin()
	time.Sleep(100 * time.Millisecond)
	step.end(false)
	got := out.String()
	if !strings.HasPrefix(got, "Waiting for the machine services...\n") || !strings.Contains(got, "  still waiting (0s)\n") || !regexp.MustCompile(`  failed \(\d+s\)\n$`).MatchString(got) {
		t.Fatalf("output = %q", got)
	}
	if strings.ContainsAny(got, "\r\x1b") {
		t.Fatalf("control characters off a terminal: %q", got)
	}
}

func TestPairStepOnATerminalSpinsThenLeavesOneFinishedLine(t *testing.T) {
	for _, ok := range []bool{true, false} {
		var out bytes.Buffer
		step := newPairStepFor(&out, "Connecting to Paperboat...", true)
		step.frames = selector.ASCIIFrames
		if out.Len() != 0 {
			t.Fatalf("printed before spin: %q", out.String())
		}
		step.spin()
		time.Sleep(250 * time.Millisecond)
		step.end(ok)
		step.end(!ok) // later calls do nothing
		got := out.String()
		mark := map[bool]string{true: "ok", false: "failed"}[ok]
		if !strings.Contains(got, "\r\x1b[2K  [|] Connecting to Paperboat (0s)") || !strings.Contains(got, "  [/] Connecting") {
			t.Fatalf("no ASCII spinner frames with elapsed time: %q", got)
		}
		// The finished line's elapsed time may tick to 1s on a loaded runner; the first frame above is still (0s).
		if !regexp.MustCompile(`\r\x1b\[2K  \[`+mark+`\] Connecting to Paperboat \(\d+s\)\n$`).MatchString(got) || strings.Count(got, "\n") != 1 {
			t.Fatalf("line not cleaned up with %s: %q", mark, got)
		}
	}
}

// G-33: the certificate dialog notice from the helper stopped the spinner and left 28 s of silence. Helper output
// now prints above the spinner, which keeps going until the step ends.
func TestPairStepKeepsSpinningAroundHelperOutput(t *testing.T) {
	var out bytes.Buffer
	step := newPairStepFor(&out, "Starting the machine services...", true)
	step.frames = selector.ASCIIFrames
	step.spin()
	time.Sleep(150 * time.Millisecond)
	if _, err := step.stopOnWrite(&out).Write([]byte("helper says hi\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	step.end(true)
	got := out.String()
	at := strings.Index(got, "\r\x1b[2Khelper says hi\n")
	if at < 0 || !strings.Contains(got[at:], "] Starting the machine services (0s)") || !strings.HasSuffix(got, "  [ok] Starting the machine services (0s)\n") {
		t.Fatalf("helper output not above a still-running spinner: %q", got)
	}
}

func TestPairStepPendingEnvironmentEndsPendingNotFailed(t *testing.T) {
	var out bytes.Buffer
	step := newPairStepFor(&out, "Setting up encrypted environment...", true)
	step.spin()
	step.endPending(true)
	if got := out.String(); !strings.HasSuffix(got, "\r\x1b[2K  [pending] Setting up encrypted environment (0s)\n") || strings.Contains(got, "failed") {
		t.Fatalf("pending step = %q", got)
	}
	out.Reset()
	newPairStepFor(&out, "Setting up encrypted environment...", true).endPending(false)
	if got := out.String(); got != "\r\x1b[2K  [ok] Setting up encrypted environment (0s)\n" {
		t.Fatalf("ready step = %q", got)
	}
}

func TestPairStepUsesBrailleFramesOnAUTF8Terminal(t *testing.T) {
	var out bytes.Buffer
	step := newPairStepFor(&out, "Waiting for approval...", true)
	step.frames = spinnerFramesFor(func(key string) string { return map[string]string{"LANG": "en_US.UTF-8"}[key] })
	step.spin()
	time.Sleep(150 * time.Millisecond)
	step.end(true)
	if got := out.String(); !strings.Contains(got, "\r\x1b[2K  [⠋] Waiting for approval (0s)") || !strings.Contains(got, "  [⠙] Waiting") {
		t.Fatalf("no braille frames: %q", got)
	}
}

func TestSpinnerFramesFollowTheLocale(t *testing.T) {
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	for _, c := range []struct {
		values  map[string]string
		braille bool
	}{
		{map[string]string{"LANG": "en_US.UTF-8"}, true},
		{map[string]string{"LC_CTYPE": "UTF-8"}, true},
		{map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"}, false},
		{map[string]string{"LANG": "de_DE.utf8"}, true},
		{map[string]string{}, false},
		{map[string]string{"TERM": "xterm-256color"}, true}, // a container: no language set, a modern terminal
		{map[string]string{"TERM": "linux"}, false},
		// Over SSH into Windows the terminal is the other computer's: pb's screens showed no boat there (2026-12-26).
		{map[string]string{"SSH_CONNECTION": "192.0.2.1 50000 192.0.2.2 22"}, runtime.GOOS == "windows"},
	} {
		if got := selector.UTF8Locale(env(c.values)); got != c.braille {
			t.Fatalf("%v: utf8 = %v", c.values, got)
		}
	}
}

// G-33: pb login runs the bootstrap through a tee (terminal + failure tail); its steps must still spin on a console.
func TestTerminalTeeKeepsTheTerminalAnswer(t *testing.T) {
	t.Setenv("TERM", "xterm")
	var copy bytes.Buffer
	if writerIsTerminal(TerminalTee(fakeTerminal{&bytes.Buffer{}}, &copy)) != true {
		t.Fatal("a tee to a terminal reports no terminal")
	}
	if writerIsTerminal(TerminalTee(&bytes.Buffer{}, &copy)) {
		t.Fatal("a tee to a buffer reports a terminal")
	}
	tee := TerminalTee(fakeTerminal{&bytes.Buffer{}}, &copy)
	if _, err := tee.Write([]byte("x")); err != nil || copy.String() != "x" {
		t.Fatalf("copy %q, err %v", copy.String(), err)
	}
}

type fakeTerminal struct{ *bytes.Buffer }

func (fakeTerminal) IsTerminal() bool { return true }
