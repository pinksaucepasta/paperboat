//go:build !windows

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A failed external command in an uninstall stage named no reason (golden G-16/G-07: systemctl's CommandError with
// no output in the report). Its error and failure detail carry the exit code and the end of its output: bounded, on
// one line, without control characters, and without any NAME=value value.
func TestCommandErrorNamesItsExitCodeAndABoundedSanitizedReason(t *testing.T) {
	err := ExecRunner{}.Run(context.Background(), "sh", "-c", `printf 'noise %.0s' $(seq 400); printf '\033[1mPAPERBOAT_TOKEN=s3cr3t\r\nFailed to stop paperboat-session-owner.service: Job canceled.\n' >&2; exit 3`)
	var command *CommandError
	if !errors.As(err, &command) {
		t.Fatalf("err = %T %v", err, err)
	}
	if command.ExitCode() != 3 {
		t.Fatalf("exit code = %d", command.ExitCode())
	}
	excerpt := command.Excerpt()
	if len(excerpt) > commandExcerptBytes+len("…") || !strings.HasSuffix(excerpt, "Failed to stop paperboat-session-owner.service: Job canceled.") {
		t.Fatalf("excerpt (%d bytes) = %q", len(excerpt), excerpt)
	}
	if strings.Contains(excerpt, "s3cr3t") || !strings.Contains(excerpt, "PAPERBOAT_TOKEN=…") || strings.ContainsFunc(excerpt, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		t.Fatalf("excerpt not sanitized: %q", excerpt)
	}
	if detail := command.FailureDetail(); !strings.HasPrefix(detail, "sh exit 3: ") || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("detail = %q, error = %q", detail, err.Error())
	}
	if (&CommandError{Tool: "systemctl", Cause: context.Canceled}).FailureDetail() != "systemctl exit -1" {
		t.Fatal("a command that did not exit has no exit code")
	}
}
