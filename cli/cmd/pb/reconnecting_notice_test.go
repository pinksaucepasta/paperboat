package main

import (
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/statusbar"
)

// The key that reconnects now is whole on every width; what matters less goes first.
func TestReconnectingNoticeFitsTheWindow(t *testing.T) {
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for buffer := make([]byte, 4096); ; {
			if _, err := input.Read(buffer); err != nil {
				return
			}
		}
	}()
	const machine = "a-machine-of-20-char"
	shown := config.DefaultStatusBarConfig()
	bar := statusbar.New(statusbar.Options{Mode: statusbar.ModeAuto, Term: "xterm-256color", Input: input, Output: output,
		IsTerminal: func(int) bool { return true }, GetSize: func(int) (int, int, error) { return 80, 24, nil },
		Layout: statusbar.Layout{Left: shown.Left, Center: shown.Center, Right: shown.Right}})
	t.Cleanup(func() { _ = bar.Close(); _ = output.Close(); <-drained; _ = input.Close() })
	bar.SetIdentity(machine, "default")
	bar.SetTransport("direct")
	bar.SetConnection("reconnecting")
	notice := reconnectingNotice(machine)
	bar.LoadingPersistent(notice[0], notice[1:]...)
	for width, want := range map[int]string{120: notice[0], 80: notice[0], 60: notice[1], 40: notice[2], 24: notice[3]} {
		if got := bar.Render(width); !strings.Contains(got, want) {
			t.Errorf("%d columns: %q, want %q whole", width, got, want)
		}
	}
}
