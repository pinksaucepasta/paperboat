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
	category := "conflict"
	if strings.HasSuffix(code, "authentication_required") {
		category = "authentication"
	}
	refuse := func(code string) {
		fmt.Fprintf(os.Stdout, `{"ok":false,"error":{"code":%q,"category":%q}}`, code, category)
		os.Exit(1)
	}
	if early, ok := strings.CutPrefix(code, "early "); ok {
		refuse(early)
	}
	fmt.Fprintln(os.Stderr, `{"event":"transfer_progress","bytes_sent":3}`)
	fmt.Fprintln(os.Stderr, "not json")
	fmt.Fprintln(os.Stderr, `{"event":"transfer_progress","bytes_sent":5}`)
	fmt.Fprintln(os.Stderr, strings.Repeat("x", 1<<20))
	if code != "" {
		refuse(code)
	}
	os.Exit(0)
}

// Only a refusal before the first byte says the machine is not signed in as the asker; the same code later is a failure.
func TestInboxSendNotSignedInIsKnownBeforeAnythingIsSent(t *testing.T) {
	for code, want := range map[string]error{
		"early authentication_required": server.ErrInboxSendNotSignedIn,
		"authentication_required":       server.InboxSendFailed{Code: "authentication_required"},
		"early machine_offline":         server.InboxSendFailed{Code: "machine_offline"},
	} {
		command := exec.Command(os.Args[0], "-test.run=^TestInboxSendChild$")
		command.Env = append(os.Environ(), "PAPERBOAT_TEST_INBOX_SEND="+code)
		if err := runInboxSend(command, func(int64) {}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", code, err, want)
		}
	}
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
