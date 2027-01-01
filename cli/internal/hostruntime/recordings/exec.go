package recordings

import (
	"bytes"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// Exec is one command run with pb exec that is to be recorded.
type Exec struct {
	OperationID string
	Argv        []string
	CWD         string
	PTY         bool
	Columns     uint16
	Rows        uint16
}

// Piped output has no terminal size; its recording is played in this one.
const (
	pipedColumns = 120
	pipedRows    = 40
)

// ExecRecording is the recording of one command: its output (stdout and stderr in arrival order), size changes and
// the way it ended. Its input is never recorded, as a terminal's is not.
type ExecRecording struct {
	service *Service
	key     string
	piped   bool
	state   State

	mu   sync.Mutex // keeps the order of outputs and last
	last byte       // the last byte of piped output so far
}

// StartExec records a command from its first output on; the caller decided it is recorded and starts the command
// only after this returns. A command is recorded at most once.
func (s *Service) StartExec(exec Exec, request StartRequest) (*ExecRecording, error) {
	p, err := s.prepare(Meta{SessionID: exec.OperationID, Kind: wire.KindExec, RunAs: runAs()}, &exec, request)
	if err != nil {
		return nil, err
	}
	columns, rows := exec.Columns, exec.Rows
	if !exec.PTY || columns == 0 || rows == 0 {
		columns, rows = pipedColumns, pipedRows
	}
	state, err := s.Activate(p, columns, rows, nil)
	if err != nil {
		s.Abort(p)
		return nil, err
	}
	return &ExecRecording{service: s, key: p.meta.Key(), piped: !exec.PTY, state: state}, nil
}

func (r *ExecRecording) State() State { return r.state }

// Output records output of the command; it never blocks. Piped output gets CRLF line ends, as a terminal shows it.
func (r *ExecRecording) Output(at time.Time, data []byte) {
	if recorder := r.service.activeByKey(r.key); recorder != nil {
		if r.piped && len(data) > 0 {
			r.mu.Lock()
			defer r.mu.Unlock()
			data, r.last = crlf(r.last, data), data[len(data)-1]
		}
		recorder.enqueue(event{at: at, code: recording.CodeOutput, data: data})
	}
}

// crlf turns lone LF into CRLF and keeps CRLF (Windows commands print it already). last is the byte before data.
func crlf(last byte, data []byte) []byte {
	out := make([]byte, 0, len(data)+bytes.Count(data, []byte("\n")))
	for _, c := range data {
		if c == '\n' && last != '\r' {
			out = append(out, '\r')
		}
		out = append(out, c)
		last = c
	}
	return out
}

func (r *ExecRecording) Resize(at time.Time, columns, rows uint16) {
	if recorder := r.service.activeByKey(r.key); recorder != nil {
		recorder.enqueue(event{at: at, code: recording.CodeResize, data: []byte(recording.ResizeData(columns, rows))})
	}
}

// End closes the recording with a marker saying how the command ended ("exited 0", "killed SIGTERM", "timed out")
// and its exit code when it has one.
func (r *ExecRecording) End(at time.Time, marker string, exitCode *int) {
	recorder := r.service.activeByKey(r.key)
	if recorder == nil {
		return
	}
	recorder.mu.Lock()
	recorder.meta.ExitCode = exitCode
	recorder.mu.Unlock()
	recorder.enqueue(event{at: at, code: recording.CodeMarker, data: []byte(marker)})
	_, _ = r.service.stop(recorder, "", ReasonSessionEnded)
}

// StopExec ends a running command's recording (the team stopped recording); the command goes on.
func (s *Service) StopExec(operationID, reason string) (Meta, error) {
	return s.stop(s.activeByKey(execPrefix+operationID), "", reason)
}

// Active reports whether this process still records the recording of meta.
func (s *Service) Active(meta Meta) bool {
	r := s.activeByKey(meta.Key())
	return r != nil && r.meta.ID == meta.ID
}

// runAs is the OS user this process runs commands as, bounded for the report.
var runAs = sync.OnceValue(func() string {
	current, err := usermode.CurrentAccount()
	if err != nil {
		return ""
	}
	return reportRunAs(current.Username)
})

// reportRunAs makes an account name fit the report as wire.Report.Validate checks it: valid UTF-8, no control or
// format characters ('?' each), at most MaxRunAsBytes.
func reportRunAs(name string) string {
	name = strings.Map(func(c rune) rune {
		if wire.Unprintable(c) {
			return '?'
		}
		return c
	}, strings.ToValidUTF8(name, "?"))
	for len(name) > wire.MaxRunAsBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}
