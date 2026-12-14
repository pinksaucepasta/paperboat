package cliout

import (
	"bytes"
	"strings"
	"testing"
)

func TestPlainOutputHasNoEscapeCodesOffATerminal(t *testing.T) {
	var out bytes.Buffer
	Warning(&out, "disk is nearly full")
	want := "Warning: disk is nearly full\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	if Mark(Fail, false) != "[failed]" || Mark(OK, false) != "[ok]" || Paint(false, "1", "x") != "x" {
		t.Fatal("plain marks are not bare words")
	}
}

func TestColourMarksCarryTheWordAndAnEscapeCode(t *testing.T) {
	if got := Mark(Warn, true); !strings.Contains(got, "[warning]") || !strings.Contains(got, "\x1b[") {
		t.Fatalf("coloured mark = %q", got)
	}
}
