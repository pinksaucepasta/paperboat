package errorreport

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

// What the runtime writes for a panic in a goroutine (debug.SetCrashOutput): the value names a received file.
const crashOutput = `panic: open /data/user/0/cloud.paperboat.app/files/Inbox/secret-plans.pdf: no such file [recovered]

goroutine 42 [running]:
github.com/pinksaucepasta/paperboat/cli/appcore.(*receiver).collect(0xc000123, {0x7b, 0x2})
	/home/runner/work/paperboat/cli/appcore/inbox_receive.go:211 +0x1d
github.com/pinksaucepasta/paperboat/cli/appcore.(*Core).startReceiving.func1()
	/home/runner/work/paperboat/cli/appcore/inbox_receive.go:150 +0x55
created by github.com/pinksaucepasta/paperboat/cli/appcore.(*Core).startReceiving in goroutine 7
	/home/runner/work/paperboat/cli/appcore/inbox_receive.go:148 +0x9a

goroutine 1 [select]:
main.other()
	/home/runner/work/paperboat/cli/appcore/other.go:1 +0x1
`

type crashEvents struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (s *crashEvents) Configure(sentry.ClientOptions) {}
func (s *crashEvents) SendEvent(e *sentry.Event) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
}
func (s *crashEvents) Flush(time.Duration) bool              { return true }
func (s *crashEvents) FlushWithContext(context.Context) bool { return true }
func (s *crashEvents) Close()                                {}

// A Go panic on the phone ended the app and its stack never reached GlitchTip. The next start reports the crashed
// goroutine's frames, oldest first, with nothing of the panic value or the other goroutines.
func TestCrashIsReportedWithItsFramesAndNothingElse(t *testing.T) {
	frames := CrashFrames([]byte(crashOutput))
	want := []string{
		"appcore.(*Core).startReceiving inbox_receive.go:148",
		"appcore.(*Core).startReceiving.func1 inbox_receive.go:150",
		"appcore.(*receiver).collect inbox_receive.go:211",
	}
	if len(frames) != len(want) {
		t.Fatalf("frames = %+v; want %d", frames, len(want))
	}
	for i, frame := range frames {
		if got := frame.Function + " " + frame.Filename + ":" + strconv.Itoa(frame.Lineno); got != want[i] {
			t.Errorf("frame %d = %q; want %q", i, got, want[i])
		}
	}
	if CrashFrames([]byte("fatal error: out of memory\n")) != nil || CrashFrames(nil) != nil {
		t.Fatal("output without a goroutine trace gave frames")
	}
	trimmed := strings.ReplaceAll(crashOutput, "/home/runner/work/paperboat/", "github.com/pinksaucepasta/paperboat/")
	if got := CrashFrames([]byte(trimmed)); len(got) != 3 || got[2].Filename != "cli/appcore/inbox_receive.go" {
		t.Fatalf("trimmed crash frames = %+v; want cli/appcore/inbox_receive.go", got)
	}

	sent := &crashEvents{}
	r := NewReporterOn(sent)
	fault := r.CaptureCrash(context.Background(), "paperboat-mobile", frames)
	sent.mu.Lock()
	defer sent.mu.Unlock()
	if len(sent.events) != 1 {
		t.Fatalf("events = %d; want 1", len(sent.events))
	}
	event := sent.events[0]
	if event.Exception[0].Type != "process_panic" || event.Tags["support_reference"] != fault.SupportReference {
		t.Fatalf("event = %s %v", event.Exception[0].Type, event.Tags)
	}
	got := event.Exception[0].Stacktrace.Frames
	if len(got) != 3 || got[2].Function != "appcore.(*receiver).collect" || got[2].Lineno != 211 {
		t.Fatalf("event frames = %+v; want the crashed goroutine's", got)
	}
	var all strings.Builder
	for _, value := range event.Tags {
		all.WriteString(value)
	}
	all.WriteString(event.Exception[0].Value + event.Message)
	if strings.Contains(all.String(), "secret-plans") || strings.Contains(all.String(), "/data/") {
		t.Fatalf("the panic value reached the event: %q", all.String())
	}
}
