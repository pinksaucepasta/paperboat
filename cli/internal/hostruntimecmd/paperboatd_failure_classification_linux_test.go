//go:build linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// A refusal, a stop and a runtime cause (a read-only disk, or an unwritable state directory where the state step
// expects it) on a paperboatd start are observed as command_failed; a permission error elsewhere and an independent
// failure, alone or joined beside a refusal or runtime cause, are sent as unexpected_cli_failure (paperboatd.go
// reportPaperboatdFailure).
func TestForegroundStartFailureClassification(t *testing.T) {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	fault := errors.New("independent failure")
	readOnly := &fs.PathError{Op: "mkdir", Path: "x", Err: syscall.EROFS}
	for name, test := range map[string]struct {
		ctx      context.Context
		err      error
		expected []error
		code     string
	}{
		"refusal":                   {err: paperboatdRefusal("refused"), code: "command_failed"},
		"stopped":                   {ctx: stopped, err: fault, code: "command_failed"},
		"read-only disk":            {err: readOnly, code: "command_failed"},
		"state not writable":        {err: &fs.PathError{Op: "mkdir", Path: "x", Err: syscall.EACCES}, expected: []error{os.ErrPermission}, code: "command_failed"},
		"permission elsewhere":      {err: &fs.PathError{Op: "fork/exec", Path: "x", Err: syscall.EPERM}, code: "unexpected_cli_failure"},
		"refusal and a failure":     {err: errors.Join(paperboatdRefusal("refused"), fault), code: "unexpected_cli_failure"},
		"runtime cause and a fault": {err: errors.Join(readOnly, fault), code: "unexpected_cli_failure"},
		"failure":                   {err: fault, code: "unexpected_cli_failure"},
	} {
		ctx := test.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		var codes []string
		restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { codes = append(codes, fault.Code) })
		reportPaperboatdFailure(ctx, io.Discard, test.err, test.expected...)
		restore()
		if !slices.Equal(codes, []string{test.code}) {
			t.Errorf("%s: reported %v, want [%s]", name, codes, test.code)
		}
	}
}
