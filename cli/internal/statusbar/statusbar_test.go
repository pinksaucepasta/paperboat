package statusbar

import (
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

func newTestBar(t *testing.T, mode, terminal string, width, height int, terminalOK bool, notice time.Duration) (*Bar, *os.File) {
	t.Helper()
	input, _, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	reader, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Writer first: on Windows closing the read end waits for a pending Read (the readPipe drain), which ends only
	// once every writer is closed.
	t.Cleanup(func() { _ = output.Close(); _ = reader.Close() })
	bar := New(Options{
		Mode:           mode,
		Term:           terminal,
		NoticeDuration: notice,
		Input:          input,
		Output:         output,
		IsTerminal:     func(int) bool { return terminalOK },
		GetSize: func(int) (int, int, error) {
			return width, height, nil
		},
	})
	t.Cleanup(func() {
		if err := bar.Close(); err != nil {
			t.Errorf("close status bar: %v", err)
		}
	})
	return bar, reader
}

func textOf(t *testing.T, bar *Bar) string {
	t.Helper()
	bar.mu.Lock()
	defer bar.mu.Unlock()
	return bar.textLocked()
}

func TestIdentityNoticeAndStickyRecovery(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, 15*time.Millisecond)
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")
	if got := textOf(t, bar); got != " demo / default / connected " {
		t.Fatalf("identity = %q", got)
	}
	bar.Notice("Uploading image")
	if got := textOf(t, bar); !strings.Contains(got, "Uploading image") {
		t.Fatalf("notice = %q", got)
	}
	time.Sleep(40 * time.Millisecond)
	if got := textOf(t, bar); got != " demo / default / connected " {
		t.Fatalf("expired notice = %q", got)
	}
	bar.FailureFor("upload", "Image upload failed")
	bar.FailureFor("sync", "Config sync failed")
	bar.RecoverFailureFor("upload")
	if got := textOf(t, bar); !strings.Contains(got, "Config sync failed") {
		t.Fatalf("unrelated recovery cleared failure: %q", got)
	}
	bar.RecoverFailureFor("sync")
	if got := textOf(t, bar); got != " demo / default / connected " {
		t.Fatalf("recovered status = %q", got)
	}
}

func TestPersistentLoadingSurvivesNoticeTimeout(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, 15*time.Millisecond)
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")
	bar.LoadingPersistent("Uploading file")
	time.Sleep(40 * time.Millisecond)
	if got := textOf(t, bar); !strings.Contains(got, "Uploading file") {
		t.Fatalf("persistent loading expired: %q", got)
	}
	bar.Notice("File uploaded")
	if got := textOf(t, bar); !strings.Contains(got, "File uploaded") {
		t.Fatalf("completion did not replace loading: %q", got)
	}
	time.Sleep(40 * time.Millisecond)
	if got := textOf(t, bar); got != " demo / default / connected " {
		t.Fatalf("completion notice did not expire: %q", got)
	}
}

func TestLayoutAnchorsIdentityActivityAndConnection(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")
	bar.Loading("Uploading image")
	bar.mu.Lock()
	line := bar.layoutLocked(80)
	bar.mu.Unlock()
	if !strings.HasPrefix(line, "demo  default") || !strings.HasSuffix(line, "connected") {
		t.Fatalf("anchored layout = %q", line)
	}
	if !strings.Contains(line, "Uploading image") || !strings.Contains(line, "| Uploading image") {
		t.Fatalf("spinner activity missing from layout = %q", line)
	}
	if got := ansi.StringWidth(line); got != 80 {
		t.Fatalf("layout width = %d, want 80", got)
	}
}

func TestTransportIndicatorIsAlwaysLast(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.layout = Layout{Left: []string{"computer"}, Center: []string{}, Right: []string{"connection"}}
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")

	bar.SetTransport("direct")
	if line := bar.Render(80); !strings.HasSuffix(line, "connected  d") {
		t.Fatalf("direct indicator is not last: %q", line)
	}
	bar.SetTransport("quic")
	if line := bar.Render(80); !strings.HasSuffix(line, "connected  q") {
		t.Fatalf("QUIC indicator is not last: %q", line)
	}
	bar.SetTransport("wss")
	if line := bar.Render(80); !strings.HasSuffix(line, "connected  w") {
		t.Fatalf("WSS indicator is not last: %q", line)
	}
	bar.SetTransport("relay")
	if line := bar.Render(80); !strings.HasSuffix(line, "connected  q") {
		t.Fatalf("relay indicator is not last: %q", line)
	}
	bar.SetTransport("unknown")
	if line := bar.Render(80); !strings.HasSuffix(line, "connected") {
		t.Fatalf("unknown transport should be hidden: %q", line)
	}
}

func TestDebugVersionIsSessionScopedAndPrecedesTransport(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 96, 24, true, time.Second)
	bar.layout = Layout{Left: []string{"computer"}, Center: []string{}, Right: []string{"connection"}}
	bar.SetIdentity("win-target", "shell-1")
	bar.SetConnection("connected")
	if line := bar.Render(96); strings.Contains(line, "pb ") {
		t.Fatalf("normal session unexpectedly shows a debug version: %q", line)
	}

	bar.SetDebugVersions("2026.08.27.66", "2026.08.27.65")
	bar.SetTransport("direct")
	if line := bar.Render(96); !strings.HasSuffix(line, "connected  pb 2026.08.27.66 / host 2026.08.27.65  d") {
		t.Fatalf("debug version or transport ordering is wrong: %q", line)
	}
}

func TestLayoutUsesConfiguredRegions(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 96, 24, true, time.Second)
	bar.layout = Layout{
		Left:   []string{"terminal", "computer"},
		Center: []string{"activity"},
		Right:  []string{"connection"},
	}
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")
	bar.Loading("Uploading image")
	bar.mu.Lock()
	line := bar.layoutLocked(96)
	bar.mu.Unlock()
	if !strings.HasPrefix(line, "default  demo") {
		t.Fatalf("left layout = %q", line)
	}
	if !strings.Contains(line, "| Uploading image") {
		t.Fatalf("center layout = %q", line)
	}
	if !strings.HasSuffix(line, "connected") {
		t.Fatalf("right layout = %q", line)
	}
	if got := ansi.StringWidth(line); got != 96 {
		t.Fatalf("layout width = %d, want 96", got)
	}
}

func TestResponsiveLayoutKeepsConnectionOnANarrowScreen(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 30, 24, true, time.Second)
	bar.layout = Layout{Left: []string{"computer", "terminal"}, Center: []string{"activity"}, Right: []string{"connection"}}
	bar.SetIdentity("long-project", "default")
	bar.SetConnection("reconnecting")
	line := bar.Render(30)
	if !strings.Contains(line, "reconnecting") || strings.Contains(line, "default") {
		t.Fatalf("responsive layout = %q", line)
	}
	if ansi.StringWidth(line) != 30 {
		t.Fatalf("responsive width = %d", ansi.StringWidth(line))
	}
}

func TestLayoutAllowsExplicitlyEmptyRegions(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 30, 24, true, time.Second)
	bar.layout = Layout{Left: []string{}, Center: []string{}, Right: []string{"connection"}}
	bar.SetConnection("connected")
	bar.mu.Lock()
	line := bar.layoutLocked(30)
	bar.mu.Unlock()
	if !strings.HasSuffix(line, "connected") || ansi.StringWidth(line) != 30 {
		t.Fatalf("empty-region layout = %q", line)
	}
}

func TestFullscreenHideReleasesAndReacquiresRemoteRow(t *testing.T) {
	input, _, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	reader, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer output.Close()
	var sizes [][2]uint16
	bar := New(Options{
		Mode: ModeAuto, Fullscreen: FullscreenHide, Term: "xterm-256color", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, 24, nil },
		ViewportChanged: func(cols, rows uint16) { sizes = append(sizes, [2]uint16{cols, rows}) },
	})
	if _, rows := bar.RemoteSize(); rows != 23 {
		t.Fatalf("initial rows = %d", rows)
	}
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	if _, rows := bar.RemoteSize(); rows != 24 || !bar.suspended {
		t.Fatalf("fullscreen rows = %d suspended=%t", rows, bar.suspended)
	}
	_, _ = bar.Write([]byte("\x1bc"))
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended || bar.alternate {
		t.Fatalf("hard-reset rows = %d suspended=%t alternate=%t", rows, bar.suspended, bar.alternate)
	}
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	_, _ = bar.Write([]byte("\x1b[?1049l"))
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended {
		t.Fatalf("restored rows = %d suspended=%t", rows, bar.suspended)
	}
	if len(sizes) != 4 || sizes[0] != [2]uint16{80, 24} || sizes[1] != [2]uint16{80, 23} || sizes[2] != [2]uint16{80, 24} || sizes[3] != [2]uint16{80, 23} {
		t.Fatalf("viewport notifications = %#v", sizes)
	}
}

func TestFullscreenShowKeepsReservedRow(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.fullscreen = "show"
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended {
		t.Fatalf("rows = %d suspended=%t", rows, bar.suspended)
	}
}

func TestThemeAndSemanticColors(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	input, _, _ := os.Pipe()
	reader, output, _ := os.Pipe()
	defer input.Close()
	defer reader.Close()
	defer output.Close()
	bar := New(Options{
		Mode: ModeAuto, Theme: "dark", Colors: Colors{Accent: "#00ff88"}, Term: "xterm", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, 24, nil },
	})
	bar.SetIdentity("project", "session")
	bar.SetConnection("connected")
	line := bar.Render(80)
	if !strings.Contains(line, "\x1b[") || ansi.StringWidth(line) != 80 {
		t.Fatalf("themed line = %q width=%d", line, ansi.StringWidth(line))
	}
}

func TestTerminalTitleIsPushedAndRestored(t *testing.T) {
	input, _, _ := os.Pipe()
	reader, output, _ := os.Pipe()
	defer input.Close()
	defer reader.Close()
	bar := New(Options{
		Mode: ModeAuto, TerminalTitle: true, Term: "xterm", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, 24, nil },
	})
	bar.SetIdentity("demo", "default")
	_ = bar.Close()
	_ = output.Close()
	raw, _ := io.ReadAll(reader)
	if !strings.Contains(string(raw), "\x1b[22;0t\x1b]0;Paperboat - demo / default\x07") || !strings.Contains(string(raw), "\x1b[23;0t") {
		t.Fatalf("title lifecycle = %q", raw)
	}
}

// A screen checkpoint that enters the alternate screen must not be written under the bar's scroll margin: its last CRLF
// would scroll the first row away on a terminal that keeps the margin across the switch (seen through ConPTY).
func TestScrollMarginIsClearedBeforeTheChunkThatEntersTheAlternateScreen(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "")
	input, _, _ := os.Pipe()
	reader, output, _ := os.Pipe()
	defer input.Close()
	defer reader.Close()
	bar := New(Options{
		Mode: ModeAuto, Term: "xterm-256color", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, 24, nil },
	})
	_, _ = bar.Write([]byte("main row\r\n"))
	_, _ = bar.Write([]byte("\x1b[?10")) // split between two reads
	_, _ = bar.Write([]byte("49h\x1b[HALT_ROW\r\nrow2"))
	_ = bar.Close()
	_ = output.Close()
	raw, _ := io.ReadAll(reader)
	text := string(raw)
	enter, clear := strings.Index(text, "\x1b[?1049h"), strings.LastIndex(text[:strings.Index(text, "\x1b[?1049h")], "\x1b[r")
	if enter < 0 || clear < 0 || strings.Index(text, "main row") > clear {
		t.Fatalf("no margin reset between the main row and the alternate-screen chunk: %q", text)
	}
	// ESC[r homes the cursor and the terminal saves the cursor at ?1049h: the reset must be wrapped in a cursor
	// save/restore, or the shell prompt comes back on row 1 after vim.
	if !strings.HasPrefix(text[clear:enter], "\x1b[r\x1b[u") || !strings.HasSuffix(text[:clear], "\x1b[s") {
		t.Fatalf("margin reset before the alternate screen is not wrapped in a cursor save/restore: %q", text[:enter])
	}
}

func TestLoadingSpinnerAdvances(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.Loading("Preparing connection")
	bar.mu.Lock()
	first := bar.activityLocked()
	bar.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	bar.mu.Lock()
	second := bar.activityLocked()
	bar.mu.Unlock()
	if first == second || !strings.Contains(second, "Preparing connection") {
		t.Fatalf("spinner did not advance: first=%q second=%q", first, second)
	}
	_ = bar.Close()
}

func TestWriteDefersRedrawUntilSplitANSICompletes(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	if _, err := bar.Write([]byte("\x1b[")); err != nil {
		t.Fatal(err)
	}
	if _, err := bar.Write([]byte("2Jhello")); err != nil {
		t.Fatal(err)
	}
	if _, err := bar.Write([]byte("\x1b[r")); err != nil {
		t.Fatal(err)
	}
	_ = bar.Close()
	// Close the writer so the pipe reader can collect the complete transcript.
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "\x1b[3;1H"); got != 4 { // initial draw, erase before the clear, reset redraw, cleanup
		t.Fatalf("bottom-row operations = %d, raw=%q", got, raw)
	}
	if !strings.Contains(string(raw), "\x1b[2Jhello") {
		t.Fatalf("remote output changed: %q", raw)
	}
	if got := strings.Count(string(raw), "\x1b[1;2r"); got < 2 {
		t.Fatalf("scroll region was not restored after remote reset: %q", raw)
	}
	if !strings.Contains(string(raw), "\x1b[r") {
		t.Fatalf("scroll region was not reset on cleanup: %q", raw)
	}
	if strings.Contains(string(raw), "\x1b7") {
		t.Fatalf("renderer changed the remote DEC cursor slot: %q", raw)
	}
	if !strings.Contains(string(raw), "\x1b[0m\x1b[7m") || !strings.Contains(string(raw), "connecting\x1b[0m\x1b[u") {
		t.Fatalf("renderer did not paint its reverse-video bar from default colours and restore the remote's: %q", raw)
	}
}

func TestResetRemoteStateDiscardsPartialANSIAndSavedState(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	bar.fullscreen = FullscreenHide
	if _, err := bar.Write([]byte("\x1b[?1049h")); err != nil {
		t.Fatal(err)
	}
	if _, err := bar.Write([]byte("\x1b[")); err != nil {
		t.Fatal(err)
	}
	bar.mu.Lock()
	bar.appCursorSaved = true
	bar.appInverse = true
	bar.synchronized = true
	bar.mu.Unlock()
	bar.ResetRemoteState()
	bar.mu.Lock()
	defer bar.mu.Unlock()
	if bar.ansiState != byte(parser.GroundState) || bar.appCursorSaved || bar.appInverse || bar.synchronized || !bar.alternate || !bar.suspended || !bar.scrollDirty || !bar.redrawPending {
		t.Fatalf("state was not reset: %#v", bar)
	}
}

func TestClearForExitRestoresAndClearsFullViewport(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	bar.ClearForExit()
	closeDone := make(chan struct{})
	go func() {
		_ = bar.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("Close blocked after ClearForExit")
	}
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\x1b[r\x1b[2J\x1b[H") || !bar.closed || bar.enabled {
		t.Fatalf("exit clear state closed=%v enabled=%v raw=%q", bar.closed, bar.enabled, raw)
	}
}

func TestPlainRemoteOutputDoesNotRedrawStatusBar(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	if _, err := bar.Write([]byte("plain remote output")); err != nil {
		t.Fatal(err)
	}
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "\x1b[3;1H"); got != 2 { // initial draw and cleanup
		t.Fatalf("plain output caused status redraw: count=%d raw=%q", got, raw)
	}
}

func TestDefersRedrawWhileRemoteUsesANSICursorSave(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	if _, err := bar.Write([]byte("\x1b[s")); err != nil {
		t.Fatal(err)
	}
	bar.Notice("Uploading image")
	if _, err := bar.Write([]byte("remote output")); err != nil {
		t.Fatal(err)
	}
	if _, err := bar.Write([]byte("\x1b[u")); err != nil {
		t.Fatal(err)
	}
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "\x1b[3;1H"); got != 3 { // initial draw, post-restore draw, cleanup
		t.Fatalf("unexpected redraw while remote cursor was saved: %d, raw=%q", got, raw)
	}
}

func TestAppleTerminalSavesTheCursorWithDECSCAndDefersToTheRemotesSave(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	if _, err := bar.Write([]byte("\x1b7")); err != nil {
		t.Fatal(err)
	}
	bar.Notice("Uploading image")
	if _, err := bar.Write([]byte("remote output\x1b8")); err != nil {
		t.Fatal(err)
	}
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "\x1b[s") || strings.Contains(s, "\x1b[u") {
		t.Fatalf("Terminal.app ignores CSI s/u, the bar wrote one: %q", s)
	}
	if got := strings.Count(s, "\x1b[3;1H"); got != 3 { // initial draw, post-restore draw, cleanup
		t.Fatalf("redraw while the remote's DECSC was pending: %d, raw=%q", got, s)
	}
}

// Terminal.app scrolls the screen one line at the alternate-screen swap when the bar filled the last column.
func TestAppleTerminalBarLeavesTheLastColumnFree(t *testing.T) {
	for program, want := range map[string]int{"Apple_Terminal": 39, "iTerm.app": 40} {
		t.Run(program, func(t *testing.T) {
			t.Setenv("TERM_PROGRAM", program)
			bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
			_ = bar.Close()
			if output, ok := bar.out.(*os.File); ok {
				_ = output.Close()
			}
			raw, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			s := string(raw)
			start := strings.Index(s, "\x1b[3;1H\x1b[2K")
			if start < 0 {
				t.Fatalf("no bar draw: %q", s)
			}
			row := s[start+len("\x1b[3;1H\x1b[2K"):]
			row = strings.TrimPrefix(row, "\x1b[0m\x1b[7m")
			row = row[:strings.Index(row, "\x1b[0m")]
			if got := ansi.StringWidth(row); got != want {
				t.Fatalf("%s: bar row is %d columns, want %d: %q", program, got, want, row)
			}
		})
	}
}

func TestDefersRedrawDuringSynchronizedOutput(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	if _, err := bar.Write([]byte("\x1b[?2026hframe-a")); err != nil {
		t.Fatal(err)
	}
	bar.Notice("Reconnected")
	if _, err := bar.Write([]byte("frame-b")); err != nil {
		t.Fatal(err)
	}
	if _, err := bar.Write([]byte("\x1b[?2026l")); err != nil {
		t.Fatal(err)
	}
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	transcript := string(raw)
	start := strings.Index(transcript, "\x1b[?2026h")
	end := strings.Index(transcript, "\x1b[?2026l")
	if start < 0 || end < start {
		t.Fatalf("missing synchronized frame: %q", transcript)
	}
	if strings.Contains(transcript[start:end], "\x1b[3;1H") {
		t.Fatalf("status bar redrew inside synchronized frame: %q", transcript[start:end])
	}
	if !strings.Contains(transcript[end+len("\x1b[?2026l"):], "\x1b[3;1H") {
		t.Fatalf("status bar did not redraw after synchronized frame: %q", transcript)
	}
}

func TestStatusUpdatesCoalesceToOneDisplayFrame(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	for i := 0; i < 100; i++ {
		bar.SetConnection("connecting")
	}
	time.Sleep(30 * time.Millisecond)
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "\x1b[3;1H"); got != 3 { // initial, one coalesced frame, cleanup
		t.Fatalf("status updates rendered %d frames: %q", got, raw)
	}
}

func TestRemoteOutputPrecedesPendingStatusFrame(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	bar.Notice("pending")
	if _, err := bar.Write([]byte("REMOTE")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	transcript := string(raw)
	remote := strings.Index(transcript, "REMOTE")
	pending := strings.Index(transcript, "pending")
	if remote < 0 || pending < 0 || remote > pending {
		t.Fatalf("remote output was not prioritized: %q", transcript)
	}
}

func TestSlowOutputAppliesBoundedBackpressure(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 40, 3, true, time.Second)
	payload := make([]byte, 64<<10)
	const writers = 70
	var wg sync.WaitGroup
	wg.Add(writers)
	done := make(chan struct{}, writers)
	for range writers {
		go func() {
			defer wg.Done()
			_, _ = bar.Write(payload)
			done <- struct{}{}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	if completed := len(done); completed == writers {
		t.Fatal("slow stdout did not apply backpressure")
	}
	drainDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, reader)
		close(drainDone)
	}()
	wg.Wait()
	_ = bar.Close()
	if output, ok := bar.out.(*os.File); ok {
		_ = output.Close()
	}
	<-drainDone
}

func TestTruncationAndFallbackModes(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 8, 2, true, time.Second)
	bar.SetIdentity("very-long-project", "default")
	bar.mu.Lock()
	line := ansi.Truncate(bar.textLocked(), 8, "")
	bar.mu.Unlock()
	if got := ansi.StringWidth(line); got > 8 {
		t.Fatalf("width = %d, line=%q", got, line)
	}
	bar.mu.Lock()
	fullWidth := ansi.Truncate(bar.textLocked(), 8, "")
	if padding := 8 - ansi.StringWidth(fullWidth); padding > 0 {
		fullWidth += strings.Repeat(" ", padding)
	}
	bar.mu.Unlock()
	if got := ansi.StringWidth(fullWidth); got != 8 {
		t.Fatalf("full-width status = %d, line=%q", got, fullWidth)
	}
	for _, tc := range []struct {
		mode, term string
		height     int
		terminalOK bool
	}{
		{ModeOff, "xterm", 24, true},
		{ModeAuto, "dumb", 24, true},
		{ModeAuto, "xterm", 1, true},
		{ModeAuto, "xterm", 24, false},
	} {
		fallback, _ := newTestBar(t, tc.mode, tc.term, 80, tc.height, tc.terminalOK, time.Second)
		if fallback.Enabled() {
			t.Fatalf("bar enabled for %+v", tc)
		}
		_, rows := fallback.RemoteSize()
		if rows != uint16(tc.height) {
			t.Fatalf("fallback rows = %d, want %d for %+v", rows, tc.height, tc)
		}
	}
}

func TestRemoteSizeRestoresAndReappliesMarginAcrossSmallResize(t *testing.T) {
	height := 4
	input, _, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	reader, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	bar := New(Options{
		Mode:           ModeAuto,
		Term:           "xterm-256color",
		NoticeDuration: time.Second,
		Input:          input,
		Output:         output,
		IsTerminal:     func(int) bool { return true },
		GetSize: func(int) (int, int, error) {
			return 80, height, nil
		},
	})
	if cols, rows := bar.RemoteSize(); cols != 80 || rows != 3 {
		t.Fatalf("initial remote size = %dx%d, want 80x3", cols, rows)
	}
	height = 1
	if cols, rows := bar.RemoteSize(); cols != 80 || rows != 1 || bar.Enabled() {
		t.Fatalf("small terminal size = %dx%d enabled=%v", cols, rows, bar.Enabled())
	}
	height = 5
	if cols, rows := bar.RemoteSize(); cols != 80 || rows != 4 || !bar.Enabled() {
		t.Fatalf("restored remote size = %dx%d enabled=%v", cols, rows, bar.Enabled())
	}
	bar.PrepareRemoteViewport()
	_ = bar.Close()
	_ = output.Close()
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\x1b[1;4r") || !strings.Contains(string(raw), "\x1b[5;1H") || !strings.Contains(string(raw), "\x1b[4;1H") {
		t.Fatalf("status bar did not redraw after resize: %q", raw)
	}
}

func BenchmarkWritePlainRemoteOutput(b *testing.B) {
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer output.Close()
	input, err := os.Open(os.DevNull)
	if err != nil {
		b.Fatal(err)
	}
	defer input.Close()
	bar := New(Options{Mode: ModeAuto, Term: "xterm-256color", Input: input, Output: output, IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 120, 40, nil }})
	defer bar.Close()
	payload := []byte("terminal output without control sequences\r\n")
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for range b.N {
		if _, err := bar.Write(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteANSIRemoteOutput(b *testing.B) {
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer output.Close()
	input, err := os.Open(os.DevNull)
	if err != nil {
		b.Fatal(err)
	}
	defer input.Close()
	bar := New(Options{Mode: ModeAuto, Term: "xterm-256color", Input: input, Output: output, IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 120, 40, nil }})
	defer bar.Close()
	payload := []byte("\x1b[38;5;42mcolored terminal output\x1b[0m\r\n")
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for range b.N {
		if _, err := bar.Write(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRecordingMarkLeadsAndSurvivesNarrowWidths(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")
	bar.SetRecording(true)
	if line := bar.Render(80); !strings.HasPrefix(line, "● REC  demo") {
		t.Fatalf("REC does not lead: %q", line)
	}
	if line := bar.Render(30); !strings.HasPrefix(line, "● REC") {
		t.Fatalf("REC dropped at 30 columns: %q", line)
	}
	bar.SetRecording(false)
	if line := bar.Render(80); strings.Contains(line, "REC") {
		t.Fatalf("REC still shown: %q", line)
	}
}

// REC is painted when it is set, ahead of any output that follows, not at the next 60 Hz redraw.
func TestRecordingMarkIsPaintedWhenSet(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.SetIdentity("demo", "default")
	bar.SetConnection("connected")
	time.Sleep(100 * time.Millisecond) // the first paint of the bar settles
	bar.mu.Lock()
	bar.redrawPending = false
	bar.mu.Unlock()
	bar.SetRecording(true)
	bar.mu.Lock()
	pending := bar.redrawPending
	bar.mu.Unlock()
	if pending {
		t.Fatal("REC waits for the coalesced redraw")
	}
}

func TestTerminalNameWindowsHasNoTERM(t *testing.T) {
	for _, c := range []struct{ option, env, goos, want string }{
		{"", "", "windows", "xterm-256color"}, // cmd.exe / PowerShell: no TERM
		{"", "", "linux", ""},                 // no TERM on Unix stays ineligible
		{"", "dumb", "windows", "dumb"},
		{"xterm", "screen", "windows", "xterm"},
	} {
		if got := terminalName(c.option, c.env, c.goos); got != c.want {
			t.Errorf("terminalName(%q, %q, %q) = %q, want %q", c.option, c.env, c.goos, got, c.want)
		}
	}
}

// While the session is recorded the bar keeps its row in full-screen applications, whether the recording began before
// or inside them.
func TestRecordingKeepsTheBarInFullscreenApplications(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.SetRecording(true)
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended {
		t.Fatalf("recorded, entering: rows = %d suspended=%t", rows, bar.suspended)
	}
	bar.SetRecording(false)
	_, _ = bar.Write([]byte("\x1b[?1049l"))
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	if _, rows := bar.RemoteSize(); rows != 24 || !bar.suspended {
		t.Fatalf("not recorded, entering: rows = %d suspended=%t", rows, bar.suspended)
	}
	bar.SetRecording(true)
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended {
		t.Fatalf("recording started inside: rows = %d suspended=%t", rows, bar.suspended)
	}
	_, _ = bar.Write([]byte("\x1b[?1049l"))
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended {
		t.Fatalf("re-entering while recorded: rows = %d suspended=%t", rows, bar.suspended)
	}
}

// A link that stops answering is shown inside a full-screen application too, and the remote is not resized over it: that
// would wait for a link, with the bar locked.
func TestReconnectingIsShownInFullscreenApplications(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	bar.SetViewportChanged(func(cols, rows uint16) { t.Errorf("resized the remote to %dx%d on a dead link", cols, rows) })
	bar.SetConnection("reconnecting")
	bar.LoadingPersistent("Reconnecting: no reply from laptop")
	if _, rows := bar.RemoteSize(); rows != 23 || bar.suspended {
		t.Fatalf("rows = %d suspended=%t, want the bar's row back", rows, bar.suspended)
	}
	_ = reader.SetReadDeadline(time.Now().Add(5 * time.Second))
	var shown []byte
	for buffer := make([]byte, 4096); !strings.Contains(string(shown), "no reply from laptop"); {
		n, err := reader.Read(buffer)
		if err != nil {
			t.Fatalf("the notice was not painted: %v in %q", err, shown)
		}
		shown = append(shown, buffer[:n]...)
	}
	if released := bar.SetConnection("connected"); !released {
		t.Fatal("the application is not asked to draw its last row again")
	}
	if _, rows := bar.RemoteSize(); rows != 24 || !bar.suspended {
		t.Fatalf("connected again: rows = %d suspended=%t, want the whole screen", rows, bar.suspended)
	}
	bar.SetViewportChanged(nil)
	bar.SetRecording(true)
	if bar.SetConnection("connected") || bar.suspended {
		t.Fatal("REC lost its row")
	}
	bar.SetRecording(false)
	_, _ = bar.Write([]byte("\x1b[?1049l"))
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	if _, rows := bar.RemoteSize(); rows != 24 || !bar.suspended {
		t.Fatalf("the next application: rows = %d suspended=%t, want the whole screen", rows, bar.suspended)
	}
}

// After the window grew, the next draw erases the bar row of the old height before painting the bar on the new last
// row.
func TestTallerWindowErasesTheOldBarRow(t *testing.T) {
	input, _, _ := os.Pipe()
	reader, output, _ := os.Pipe()
	defer input.Close()
	defer reader.Close()
	rows := 24
	bar := New(Options{
		Mode: ModeAuto, Term: "xterm-256color", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, rows, nil },
	})
	bar.RemoteSize()
	rows = 30
	bar.RemoteSize()
	bar.mu.Lock()
	bar.drawNowLocked()
	bar.mu.Unlock()
	_ = bar.Close()
	_ = output.Close()
	raw, _ := io.ReadAll(reader)
	erase, paint := strings.Index(string(raw), "\x1b[24;1H\x1b[2K"), strings.LastIndex(string(raw), "\x1b[30;1H\x1b[2K")
	if erase < 0 || paint < 0 || erase > paint {
		t.Fatalf("old row 24 not erased before the bar is painted on row 30: erase=%d paint=%d in %q", erase, paint, raw)
	}
}

// A clear (ESC[2J) in a chunk that ends inside the next escape sequence must not be forgotten, or the bar stays blank
// until the window is resized.
func TestEraseInAChunkEndingMidSequenceStillRepaintsTheBar(t *testing.T) {
	bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 98, 28, true, time.Second)
	bar.SetIdentity("rx24c-m", "s")
	bar.SetConnection("connected")
	bar.SetRecording(true)
	readPipe(reader)
	_, _ = bar.Write([]byte("\x1b[H\x1b[2J\x1b[2;1H~\x1b[11;"))
	_, _ = bar.Write([]byte("1H~\x1b[27;1H-- INSERT --"))
	time.Sleep(300 * time.Millisecond)
	if out := readPipe(reader); !strings.Contains(out, "\x1b[28;1H\x1b[2K") {
		t.Fatalf("bar not repainted after a clear split across chunks: %q", out)
	}
}

// readPipe returns what reached r since the last call, once output paused for 50 ms. A goroutine drains r: an
// anonymous pipe on Windows ignores read deadlines, so a deadline-bounded Read blocked the test for 15 minutes.
func readPipe(r *os.File) string {
	value, started := pipeReaders.LoadOrStore(r, &pipeReader{})
	reader := value.(*pipeReader)
	if !started {
		go func() {
			buf := make([]byte, 65536)
			for {
				n, err := r.Read(buf)
				reader.mu.Lock()
				reader.buf.Write(buf[:n])
				reader.mu.Unlock()
				if err != nil {
					return
				}
			}
		}()
	}
	for last := -1; ; time.Sleep(50 * time.Millisecond) {
		reader.mu.Lock()
		n := reader.buf.Len()
		if n == last {
			out := reader.buf.String()
			reader.buf.Reset()
			reader.mu.Unlock()
			return out
		}
		reader.mu.Unlock()
		last = n
	}
}

type pipeReader struct {
	mu  sync.Mutex
	buf strings.Builder
}

var pipeReaders sync.Map // *os.File -> *pipeReader

// The bar sets its own colours: reverse video alone would take the application's colours under vim.
func TestBarStartsFromDefaultColoursAndRestoresTheApplications(t *testing.T) {
	bar, _ := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
	bar.SetIdentity("demo", "default")
	_, _ = bar.Write([]byte("\x1b[42;30mvim"))
	bar.mu.Lock()
	style, restore := bar.barStyleLocked()
	bar.mu.Unlock()
	if style != "\x1b[0m\x1b[7m" || restore != "\x1b[0m\x1b[42;30m" {
		t.Fatalf("style = %q restore = %q", style, restore)
	}
}

// VTE re-flows the main screen it keeps while the application owns the alternate one, so the bar row is erased from the
// main screen before the alternate screen is entered, and painted again on the screen shown.
func TestBarRowLeavesTheMainScreenBeforeTheAlternateScreenIsEntered(t *testing.T) {
	for name, configure := range map[string]func(*Bar){
		"hide":      func(b *Bar) { b.fullscreen = FullscreenHide },
		"show":      func(b *Bar) { b.fullscreen = "show" },
		"recording": func(b *Bar) { b.fullscreen = FullscreenHide; b.SetRecording(true) },
	} {
		t.Run(name, func(t *testing.T) {
			bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
			configure(bar)
			bar.RemoteSize()
			time.Sleep(200 * time.Millisecond)
			readPipe(reader)
			_, _ = bar.Write([]byte("\x1b[?1049h\x1b[H\x1b[2Jvim"))
			time.Sleep(300 * time.Millisecond)
			out := readPipe(reader)
			erase, enter := strings.Index(out, "\x1b[24;1H\x1b[2K"), strings.Index(out, "\x1b[?1049h")
			if erase < 0 || enter < 0 || erase > enter {
				t.Fatalf("bar row 24 not erased before the alternate screen is entered: %q", out)
			}
			if name != "hide" && !strings.Contains(out[enter:], "\x1b[24;1H\x1b[2K") {
				t.Fatalf("bar not painted again on the alternate screen: %q", out)
			}
			_, _ = bar.Write([]byte("\x1b[?1049l"))
			time.Sleep(300 * time.Millisecond)
			if out := readPipe(reader); !strings.Contains(out, "\x1b[24;1H\x1b[2K") {
				t.Fatalf("bar not painted again on the main screen after the application left: %q", out)
			}
		})
	}
}

// VTE pushes a cleared screen into its scrollback, the bar row with it, and pulls the row back when the window grows.
// Every clear of the main screen (the remote's, the attach's, the exit's) and of a visible alternate screen erases the
// bar row first.
func TestBarRowIsErasedBeforeAClearOfTheMainScreen(t *testing.T) {
	row := "\x1b[24;1H\x1b[2K"
	t.Run("remote clear", func(t *testing.T) {
		bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
		bar.RemoteSize()
		time.Sleep(200 * time.Millisecond)
		readPipe(reader)
		_, _ = bar.Write([]byte("\x1b[H\x1b[2")) // split between two reads
		_, _ = bar.Write([]byte("Jprompt"))
		time.Sleep(300 * time.Millisecond)
		out := readPipe(reader)
		erase, clear := strings.Index(out, row), strings.Index(out, "\x1b[2J")
		if erase < 0 || clear < 0 || erase > clear || strings.LastIndex(out, row) < clear {
			t.Fatalf("bar row not erased before the clear and painted again after it: %q", out)
		}
		_, _ = bar.Write([]byte("\x1b[?1049h"))
		time.Sleep(300 * time.Millisecond)
		readPipe(reader)
		_, _ = bar.Write([]byte("\x1b[H\x1b[2J"))
		time.Sleep(300 * time.Millisecond)
		if out := readPipe(reader); strings.Contains(out[:strings.Index(out, "\x1b[2J")], row) {
			t.Fatalf("hidden bar row erased before a clear of the alternate screen: %q", out)
		}
	})
	t.Run("recorded alternate screen", func(t *testing.T) { // iTerm2 saves a cleared alternate screen, the visible REC bar with it
		bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
		bar.SetRecording(true)
		bar.RemoteSize()
		_, _ = bar.Write([]byte("\x1b[?1049h"))
		time.Sleep(300 * time.Millisecond)
		readPipe(reader)
		_, _ = bar.Write([]byte("\x1b[H\x1b[2Jvim"))
		time.Sleep(300 * time.Millisecond)
		out := readPipe(reader)
		erase, clear := strings.Index(out, row), strings.Index(out, "\x1b[2J")
		if erase < 0 || clear < 0 || erase > clear || strings.LastIndex(out, row) < clear {
			t.Fatalf("visible bar row not erased before a clear of the alternate screen and painted again: %q", out)
		}
	})
	t.Run("attach and exit", func(t *testing.T) {
		bar, reader := newTestBar(t, ModeAuto, "xterm-256color", 80, 24, true, time.Second)
		bar.RemoteSize()
		time.Sleep(200 * time.Millisecond)
		readPipe(reader)
		bar.ClearRemoteViewport()
		if out := readPipe(reader); !strings.Contains(out, row) || strings.Index(out, row) > strings.Index(out, "\x1b[2J") {
			t.Fatalf("attach clear does not erase the bar row first: %q", out)
		}
		bar.ClearForExit()
		if out := readPipe(reader); !strings.Contains(out, row) || strings.Index(out, row) > strings.Index(out, "\x1b[2J") {
			t.Fatalf("exit clear does not erase the bar row first: %q", out)
		}
	})
}

// A taller window inside vim (recorded session) erases nothing on the alternate screen: the main screen's bar row went
// before it was entered.
func TestTallerWindowInsideAFullscreenApplicationErasesNothingOnTheAlternateScreen(t *testing.T) {
	rows := 24
	input, _, _ := os.Pipe()
	reader, output, _ := os.Pipe()
	defer input.Close()
	defer reader.Close()
	bar := New(Options{
		Mode: ModeAuto, Term: "xterm-256color", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, rows, nil },
	})
	bar.SetRecording(true)
	bar.RemoteSize()
	_, _ = bar.Write([]byte("\x1b[?1049h"))
	time.Sleep(300 * time.Millisecond)
	readPipe(reader)
	rows = 30
	bar.RemoteSize()
	time.Sleep(300 * time.Millisecond)
	out := readPipe(reader)
	_ = bar.Close()
	if strings.Contains(out, "\x1b[24;1H\x1b[2K") || !strings.Contains(out, "\x1b[30;1H\x1b[2K") {
		t.Fatalf("old bar row erased on the alternate screen, or the new row not painted: %q", out)
	}
}

func TestEveryThemeLooksDifferent(t *testing.T) {
	seen := map[string]string{}
	for _, theme := range []string{ThemeTerminal, "dark", ThemeLight} {
		style, _ := (&Bar{theme: theme}).barStyleLocked()
		if other, ok := seen[style]; ok {
			t.Fatalf("theme %s looks like %s", theme, other)
		}
		seen[style] = theme
	}
}
