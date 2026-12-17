package errorreport

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/getsentry/sentry-go"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// maxCrashFrames bounds the frames kept from a crash: the crashed goroutine's, as safeStack keeps 24 of a live call.
const maxCrashFrames = 64

// CrashFrames is the stack of the goroutine that crashed, read from what the Go runtime wrote at the crash
// (debug.SetCrashOutput): function names and file:line only, oldest call first as Sentry orders frames. The panic
// value, the arguments and every other goroutine are left out: they can hold what a user typed or received. Nil when
// out holds no goroutine trace.
func CrashFrames(out []byte) []sentry.Frame {
	lines := strings.Split(string(out), "\n")
	start := slices.IndexFunc(lines, func(line string) bool {
		line = strings.TrimSpace(line)
		return strings.HasPrefix(line, "goroutine ") && strings.HasSuffix(line, ":")
	})
	if start < 0 {
		return nil
	}
	var frames []sentry.Frame
	for i := start + 1; i+1 < len(lines) && len(frames) < maxCrashFrames; i += 2 {
		function, location := strings.TrimSpace(lines[i]), lines[i+1]
		if function == "" || !strings.HasPrefix(location, "\t") {
			break
		}
		function = strings.TrimPrefix(function, "created by ")
		function, _, _ = strings.Cut(function, " in goroutine ")
		if open := strings.LastIndexByte(function, '('); open > 0 && strings.HasSuffix(function, ")") {
			function = function[:open] // the arguments
		}
		if slash := strings.LastIndex(function, "/"); slash >= 0 {
			function = function[slash+1:]
		}
		location, _, _ = strings.Cut(strings.TrimSpace(location), " +")
		colon := strings.LastIndexByte(location, ':')
		if colon < 0 {
			break
		}
		line, err := strconv.Atoi(location[colon+1:])
		if err != nil {
			break
		}
		frames = append(frames, sentry.Frame{Function: function, Filename: filepath.Base(location[:colon]), Lineno: line, InApp: true})
	}
	slices.Reverse(frames)
	return frames
}

// crashStackKey carries a crashed goroutine's frames to faultEvent in place of the reporting call's own stack.
type crashStackKey struct{}

// CaptureCrash reports a crash of an earlier run of component (code process_panic) with the crashed goroutine's
// frames (CrashFrames), so a panic that ended the process is found at the next start.
func (r *Reporter) CaptureCrash(ctx context.Context, component string, frames []sentry.Frame) Fault {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithValue(r.ambient(ctx), crashStackKey{}, frames)
	f, _ := r.captureFault(ctx, ProjectFault(ctx, component, "process", "process", "process_panic", reporting.PanicFailure{}), true, false)
	return f
}

// eventStack is the stack an event carries: a crash's own frames, else the reporting call's (skip as safeStack).
func eventStack(ctx context.Context, skip int) *sentry.Stacktrace {
	if frames, ok := ctx.Value(crashStackKey{}).([]sentry.Frame); ok && len(frames) > 0 {
		return &sentry.Stacktrace{Frames: frames}
	}
	return safeStack(skip + 1)
}
