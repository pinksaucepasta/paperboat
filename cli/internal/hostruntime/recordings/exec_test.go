package recordings

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

func execMeta(t *testing.T, s *Service, id string) Meta {
	t.Helper()
	metas, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, meta := range metas {
		if meta.ID == id {
			return meta
		}
	}
	t.Fatalf("no recording %s", id)
	return Meta{}
}

func TestExecRecordingHoldsOutputCRLFAndTheEnd(t *testing.T) {
	s, team := testService(t, Config{})
	request := StartRequest{Trigger: TriggerRule, Accounts: []string{"acct_a"}, Key: Key{Generation: 1, Public: team.PublicKey().Bytes()}, QuotaBytes: 1 << 20}
	r, err := s.StartExec(Exec{OperationID: "op_1", Argv: []string{"sh", "-c", "echo it's"}, CWD: "/srv"}, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartExec(Exec{OperationID: "op_1", Argv: []string{"true"}}, request); err != ErrRecording {
		t.Fatalf("a second recording of one run: %v", err)
	}
	now := time.Now()
	r.Output(now, []byte("out\nline"))
	r.Output(now, []byte("err\r\n"))
	code := 3
	r.End(now, "exited 3", &code)
	meta := execMeta(t, s, r.State().ID)
	if meta.EndedAt == nil || meta.Kind != wire.SessionExec || meta.SessionID != "op_1" || meta.ExitCode == nil || *meta.ExitCode != 3 || meta.RunAs == "" {
		t.Fatalf("index entry %+v", meta)
	}
	command, err := recording.OpenCommand(team.Bytes(), meta.ID, 1, meta.CommandSealed)
	if err != nil || command != `sh -c 'echo it'\''s'` {
		t.Fatalf("sealed command %q, %v", command, err)
	}
	text, last := replay(t, s, team, meta)
	lines := strings.Split(strings.TrimSpace(text), "\n")
	var header recording.Header
	if json.Unmarshal([]byte(lines[0]), &header) != nil || header.Width != 120 || header.Height != 40 || header.Paperboat.Kind != wire.SessionExec ||
		strings.Join(header.Paperboat.Argv, " ") != "sh -c echo it's" || header.Paperboat.CWD != "/srv" || header.Paperboat.Session != "op_1" {
		t.Fatalf("header %s", lines[0])
	}
	want := []recording.Event{{Code: "o", Data: "out\r\nline"}, {Code: "o", Data: "err\r\n"}, {Code: "m", Data: "exited 3"}}
	if len(lines) != 1+len(want) || !last.Final || last.EndReason != ReasonSessionEnded {
		t.Fatalf("recording:\n%s", text)
	}
	for i, w := range want {
		event, err := recording.ParseEvent([]byte(lines[1+i]))
		if err != nil || event.Code != w.Code || event.Data != w.Data {
			t.Fatalf("event %d = %s", i, lines[1+i])
		}
	}
}

func TestExecRecordingNeverSharesATerminalSessionID(t *testing.T) {
	s, team := testService(t, Config{})
	request := StartRequest{Trigger: TriggerRule, Key: Key{Generation: 1, Public: team.PublicKey().Bytes()}, QuotaBytes: 1 << 20}
	if _, err := s.Prepare("exec:op_1", request); err != ErrInvalid {
		t.Fatalf("a terminal id in the exec space: %v", err)
	}
	terminal := start(t, s, team, "op_1", 1<<20, "")
	r, err := s.StartExec(Exec{OperationID: "op_1", Argv: []string{"id"}, PTY: true, Columns: 100, Rows: 30}, request)
	if err != nil {
		t.Fatalf("an exec named like a terminal session: %v", err)
	}
	now := time.Now()
	s.Output("op_1", now, []byte("terminal"))
	s.Output("exec:op_1", now, []byte("injected"))
	r.Output(now, []byte("exec\n"))
	if s.State("exec:op_1") != nil {
		t.Fatal("the exec recording is reachable as a terminal session")
	}
	if _, err := s.Stop("exec:op_1", "", ReasonStopped); err != ErrNotRecording {
		t.Fatalf("a terminal stop reached the exec recording: %v", err)
	}
	stopped, err := s.StopExec("op_1", ReasonPolicy)
	if err != nil || stopped.EndReason != ReasonPolicy {
		t.Fatalf("stop exec: %+v, %v", stopped, err)
	}
	r.End(now, "exited 0", new(int)) // after a policy stop: nothing more is recorded
	execText, _ := replay(t, s, team, execMeta(t, s, r.State().ID))
	if !strings.Contains(execText, `"exec\n"`) || strings.Contains(execText, "terminal") || strings.Contains(execText, "injected") || strings.Contains(execText, "exited") {
		t.Fatalf("exec recording:\n%s", execText)
	}
	if !strings.Contains(execText, `"width":100,"height":30`) {
		t.Fatalf("a PTY run's recording is not its size:\n%s", execText)
	}
	if s.State("op_1") == nil || s.State("op_1").ID != terminal.ID {
		t.Fatal("the terminal recording went with the exec one")
	}
	meta, err := s.Stop("op_1", "", ReasonStopped)
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := replay(t, s, team, meta); !strings.Contains(text, "terminal") || strings.Contains(text, "exec") {
		t.Fatalf("terminal recording:\n%s", text)
	}
}
