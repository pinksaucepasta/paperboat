//go:build darwin || linux || windows

package runtime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
)

// TestInboxSendChild is pb send --json for TestInboxSendReadsProgressAndRefusal.
func TestInboxSendChild(t *testing.T) {
	code, ok := os.LookupEnv("PAPERBOAT_TEST_INBOX_SEND")
	if !ok {
		t.Skip("run by TestInboxSendReadsProgressAndRefusal")
	}
	fmt.Fprintln(os.Stderr, `{"event":"transfer_progress","bytes_sent":3}`)
	fmt.Fprintln(os.Stderr, "not json")
	fmt.Fprintln(os.Stderr, `{"event":"transfer_progress","bytes_sent":5}`)
	fmt.Fprintln(os.Stderr, strings.Repeat("x", 1<<20))
	if code != "" {
		fmt.Fprintf(os.Stdout, `{"ok":false,"error":{"code":%q}}`, code)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestInboxSendReadsProgressAndRefusal(t *testing.T) {
	for _, code := range []string{"", "machine_offline"} {
		command := exec.Command(os.Args[0], "-test.run=^TestInboxSendChild$")
		command.Env = append(os.Environ(), "PAPERBOAT_TEST_INBOX_SEND="+code)
		var sent []int64
		err := runInboxSend(command, func(bytes int64) { sent = append(sent, bytes) })
		var failed server.InboxSendFailed
		if !slices.Equal(sent, []int64{3, 5}) || (err != nil) != (code != "") || code != "" && (!errors.As(err, &failed) || failed.Code != code) {
			t.Fatalf("%q: sent %v, %v", code, sent, err)
		}
	}
}
