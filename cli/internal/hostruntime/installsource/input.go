package installsource

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// The first run of a freshly written executable waits for Windows Defender's real-time scan: about 9 s for the
	// 99 MB pb.exe on a laptop. The probe ends as soon as the program exits, so only a hung one waits this long.
	inputProbeTimeout    = 30 * time.Second
	inputProbeWaitDelay  = 250 * time.Millisecond
	maxInputProbeOutput  = 4 << 10
	maxProbeDiagnostic   = 512
	paperboatModulePath  = "github.com/pinksaucepasta/paperboat/cli"
	paperboatCommandPath = "github.com/pinksaucepasta/paperboat/cli/cmd/pb"
)

var ErrInput = errors.New("manual input is invalid or could not be staged")

type inputError struct{ cause error }

func (e inputError) Error() string { return ErrInput.Error() }

func (e inputError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrInput}
	}
	return []error{ErrInput, e.cause}
}

func inputFailure(err error) error {
	if err == nil {
		return nil
	}
	return inputError{cause: err}
}

// InspectBuild accepts only a current-platform Paperboat Go CLI executable.
// It reads Go build metadata and never runs the supplied executable. version
// is supplied by the caller that owns the version authority, such as a signed
// release index.
func InspectBuild(path, version string) (Source, error) {
	if path == "" {
		return Source{}, ErrInput
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return Source{}, sourceIOFailure(err)
	}
	before, err := os.Lstat(absPath)
	if err != nil {
		return Source{}, sourceIOFailure(err)
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return Source{}, ErrInput
	}
	if before.Size() < 1 || before.Size() > MaxBytes {
		return Source{}, ErrInput
	}
	executable, err := os.Open(absPath)
	if err != nil {
		return Source{}, sourceIOFailure(err)
	}
	defer executable.Close()
	opened, err := executable.Stat()
	if err != nil {
		return Source{}, sourceIOFailure(err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != before.Size() || opened.Size() > MaxBytes {
		return Source{}, ErrInput
	}
	info, err := buildinfo.Read(executable)
	if err != nil {
		return Source{}, sourceIOFailure(err)
	}
	if info.Main.Path != paperboatModulePath || info.Path != paperboatCommandPath {
		return Source{}, ErrInput
	}
	source, err := Inspect(absPath, version, Custom)
	if err != nil {
		return Source{}, err
	}
	current, err := os.Lstat(absPath)
	if err != nil {
		return Source{}, sourceIOFailure(err)
	}
	if !current.Mode().IsRegular() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, current) || current.Size() != opened.Size() || !current.ModTime().Equal(opened.ModTime()) {
		return Source{}, ErrInput
	}
	return source, nil
}

// InspectCandidate validates a selected executable before asking that same
// user-selected program for its JSON version. It is only appropriate for an
// explicit custom-input or already-installed-binary workflow; official
// artifacts must use the version authenticated by their signed index.
func InspectCandidate(ctx context.Context, path string) (Source, error) {
	defer diagnostics.UpdateStep("candidate_inspection")()
	if ctx == nil {
		return Source{}, ErrInput
	}
	if err := ctx.Err(); err != nil {
		return Source{}, inputFailure(err)
	}
	source, err := InspectBuild(path, "probe")
	if err != nil {
		return Source{}, err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return Source{}, inputFailure(err)
	}
	if err := source.Verify(absPath); err != nil {
		return Source{}, ErrInput
	}

	probeCtx, cancel := context.WithTimeout(ctx, inputProbeTimeout)
	defer cancel()
	command := exec.CommandContext(probeCtx, absPath, "--json", "--version")
	var output boundedProbeOutput
	output.cancel = cancel
	command.Stdin = strings.NewReader("")
	command.Stdout = &output
	var diagnostic probeStderr
	command.Stderr = &diagnostic
	processlaunch.ConfigureBackground(command)
	command.WaitDelay = inputProbeWaitDelay
	if err := command.Run(); err != nil {
		if output.overflow {
			return Source{}, ErrInput
		}
		if probeCtx.Err() != nil {
			return Source{}, &ProbeError{Status: -1, Stderr: diagnostic.lastLine(), cause: probeCtx.Err()}
		}
		// Only a program that ran and failed, or that the system will not execute as a program, is not a build.
		// Anything else (EACCES on a noexec mount, ENOSPC, EMFILE) is a local failure a retry can fix.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return Source{}, &ProbeError{Status: exit.ExitCode(), Stderr: diagnostic.lastLine()}
		}
		if errors.Is(err, syscall.ENOEXEC) {
			return Source{}, ErrInput
		}
		return Source{}, sourceIOFailure(err)
	}
	if err := probeCtx.Err(); err != nil {
		return Source{}, inputFailure(err)
	}
	if output.overflow {
		return Source{}, ErrInput
	}
	version, err := candidateVersion(output.data)
	if err != nil {
		return Source{}, err
	}
	source.Version = version
	if err := source.Validate(); err != nil {
		return Source{}, ErrInput
	}
	if err := source.Verify(absPath); err != nil {
		return Source{}, ErrInput
	}
	return source, nil
}

// ProbeError is why a candidate did not answer `--json --version`: its exit status (-1 when it did not finish) and
// the last line it wrote to stderr. It is an ErrInput.
type ProbeError struct {
	Status int
	Stderr string
	cause  error
}

func (e *ProbeError) Error() string {
	message := "asked for its version, it did not answer in time"
	if e.Status >= 0 {
		message = "asked for its version, it exited with status " + strconv.Itoa(e.Status)
	}
	if e.Stderr != "" {
		message += ": " + e.Stderr
	}
	return message
}

func (e *ProbeError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrInput}
	}
	return []error{ErrInput, e.cause}
}

// probeStderr keeps the end of what a candidate wrote to stderr.
type probeStderr struct{ tail []byte }

func (s *probeStderr) Write(p []byte) (int, error) {
	s.tail = append(s.tail, p...)
	if extra := len(s.tail) - maxProbeDiagnostic; extra > 0 {
		s.tail = s.tail[extra:]
	}
	return len(p), nil
}

// lastLine is the last non-empty line, printable characters only: the candidate is any file the user named, and its
// output reaches the terminal.
func (s *probeStderr) lastLine() string {
	lines := strings.Split(strings.TrimSpace(string(s.tail)), "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, lines[len(lines)-1]))
}

type boundedProbeOutput struct {
	data     []byte
	overflow bool
	cancel   context.CancelFunc
}

func (o *boundedProbeOutput) Write(p []byte) (int, error) {
	remaining := maxInputProbeOutput - len(o.data)
	count := min(len(p), remaining)
	if remaining > 0 {
		o.data = append(o.data, p[:count]...)
	}
	if count < len(p) {
		o.overflow = true
		if o.cancel != nil {
			o.cancel()
		}
		return count, errors.New("candidate version output exceeds limit")
	}
	return len(p), nil
}

func candidateVersion(output []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(output))
	top, err := readProbeObject(decoder, "schema_version", "ok", "data")
	if err != nil || probeJSONEOF(decoder) != nil {
		return "", ErrInput
	}
	var schema string
	var ok bool
	if json.Unmarshal(top["schema_version"], &schema) != nil || json.Unmarshal(top["ok"], &ok) != nil {
		return "", ErrInput
	}
	dataDecoder := json.NewDecoder(bytes.NewReader(top["data"]))
	data, err := readProbeObject(dataDecoder, "command", "version")
	if err != nil || probeJSONEOF(dataDecoder) != nil {
		return "", ErrInput
	}
	var command, version string
	if json.Unmarshal(data["command"], &command) != nil || json.Unmarshal(data["version"], &version) != nil || schema != "1.0" || !ok || command != "pb" {
		return "", ErrInput
	}
	return version, nil
}

func readProbeObject(decoder *json.Decoder, expectedKeys ...string) (map[string]json.RawMessage, error) {
	allowed := make(map[string]struct{}, len(expectedKeys))
	for _, key := range expectedKeys {
		allowed[key] = struct{}{}
	}
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, ErrInput
	}
	fields := make(map[string]json.RawMessage, len(expectedKeys))
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, ErrInput
		}
		if _, ok := allowed[key]; !ok {
			return nil, ErrInput
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, ErrInput
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, ErrInput
		}
		fields[key] = value
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') || len(fields) != len(expectedKeys) {
		return nil, ErrInput
	}
	return fields, nil
}

func probeJSONEOF(decoder *json.Decoder) error {
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return ErrInput
	}
	return nil
}
