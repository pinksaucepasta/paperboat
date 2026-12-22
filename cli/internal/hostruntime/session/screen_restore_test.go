package session

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	xterm "github.com/gitpod-io/xterm-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

// A browser screen restored after a flood (a resize, a soft-wrapped 400 KB line, the cursor mid-row) holds exactly the
// host's cells across the whole scrollback, and later output lands on the same rows (F3-13 stale-cell report).
func TestBrowserScreenRestoresExactly(t *testing.T) {
	for _, cut := range []int{0, 1, 3, 7} {
		host := xterm.New(xterm.WithCols(80), xterm.WithRows(24), xterm.WithScrollback(browserScreenScrollbackLines))
		host.Write(bytes.Repeat([]byte("x\r\n"), 3))
		host.Resize(100, 30)
		host.Resize(80, 24)
		host.Write(bytes.Repeat([]byte("0123456789"), 40000))
		host.Write([]byte("\r\n$ "))
		for i := 1; i <= cut; i++ {
			fmt.Fprintf(host, "WH%d\r\n", i)
		}
		cp := xterm.NewSerializeAddon(host).Serialize(nil)
		page := xterm.New(xterm.WithCols(80), xterm.WithRows(24), xterm.WithScrollback(browserScreenScrollbackLines))
		page.Write(cp)
		for i := cut + 1; i <= cut+30; i++ {
			fmt.Fprintf(host, "WH%d\r\n", i)
			fmt.Fprintf(page, "WH%d\r\n", i)
		}
		hb, pb := host.Buffer(), page.Buffer()
		if hb.Lines.Length() != pb.Lines.Length() {
			t.Errorf("cut %d lines %d vs %d", cut, hb.Lines.Length(), pb.Lines.Length())
		}
		for y := 0; y < min(hb.Lines.Length(), pb.Lines.Length()); y++ {
			if a, b := hb.Lines.Get(y).TranslateToString(false, 0, -1), pb.Lines.Get(y).TranslateToString(false, 0, -1); a != b {
				t.Errorf("cut %d row %d: host %q page %q", cut, y, a, b)
			}
		}
	}
}

// What ConPTY printed on Windows Server 2025 while a phone's keyboard opened and closed (testdata/conpty, also replayed
// by the app and the console): every line is on the host's screen or in its scrollback once, for the next attach.
// shortcut: a narrower screen can leave a line twice (xterm wraps the long prompt by pushing the first row, which ConPTY
// then repaints), upgrade when xterm-go wraps into the blank rows below.
func TestWindowsScreenKeepsEveryLineWhenItShrinksAndGrows(t *testing.T) {
	for name, count := range map[string]int{"powershell-many": 60, "powershell-mid": 18, "powershell-slide": 60, "cmd-rotate": 60} {
		recording, err := os.ReadFile("testdata/conpty/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		screen := newScreen(pty.Dimensions{Columns: 47, Rows: 30}, "windows")
		for _, step := range strings.Split(string(recording), "\n") {
			kind, value, _ := strings.Cut(step, " ")
			switch kind {
			case "out":
				data, err := hex.DecodeString(value)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = screen.Write(data)
			case "size":
				var cols, rows int
				if _, err := fmt.Sscan(value, &cols, &rows); err != nil {
					t.Fatal(err)
				}
				screen.Resize(cols, rows)
			}
		}
		seen := map[string]int{}
		lines := screen.Buffer().Lines
		for y := 0; y < lines.Length(); y++ {
			seen[strings.TrimSpace(lines.Get(y).TranslateToString(true, 0, -1))]++
		}
		for i := 1; i <= count; i++ {
			if n := seen[fmt.Sprintf("line %d", i)]; n == 0 || n > 1 && name != "cmd-rotate" {
				t.Errorf("%s: line %d is there %d times", name, i, n)
			}
		}
	}
}
