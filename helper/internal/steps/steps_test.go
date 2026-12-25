package steps

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestAStepIsTickedWhenTheNextLineComes(t *testing.T) {
	var out bytes.Buffer
	s := New(&out)
	Say(s, "Creating the database")
	Say(s, "Starting the server")
	fmt.Fprintln(s, "Logs: up to 2 GiB\nin the journal")
	Last(s)
	fmt.Fprint(s, "\nPaperboat is ready\n")
	Say(s, "Making the first backup")
	fmt.Fprintln(s, "Console  https://app.example.test")
	s.Close(false)
	const clear = "\r\x1b[K"
	want := "  Creating the database ..." + clear + "✓ Creating the database\n  Starting the server ..." + clear + "✓ Starting the server\n" +
		"  Logs: up to 2 GiB\n  in the journal\n\nPaperboat is ready\n  Making the first backup ..." + clear + "Console  https://app.example.test\n"
	if out.String() != want {
		t.Errorf("%q\nwant\n%q", out.String(), want)
	}
	out.Reset()
	Say(s, "Making the first backup")
	s.Close(true)
	if !strings.HasSuffix(out.String(), "✗ Making the first backup\n") {
		t.Errorf("a failed step: %q", out.String())
	}
	out.Reset()
	Say(&out, "Starting the server")
	if out.String() != "Starting the server\n" {
		t.Errorf("without a terminal: %q", out.String())
	}
}
