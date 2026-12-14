package installsource

import (
	"context"
	"errors"
	"strconv"
	"time"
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
