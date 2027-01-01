package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

// Sending to an offline computer is refused before anything is sent.
func TestSendRefusalsReportNothingChanged(t *testing.T) {
	cases := map[string]struct {
		err        error
		code, text string
	}{
		"offline": {&api.APIError{Status: http.StatusConflict, Code: "machine_offline", Message: "The destination machine is offline."}, "machine_offline", "offline"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result := classifyCLIJSONError(tc.err)
			if result.Code != tc.code || result.StateChanged != false || !strings.Contains(strings.ToLower(result.Message), tc.text) {
				t.Fatalf("code=%q state_changed=%v message=%q", result.Code, result.StateChanged, result.Message)
			}
		})
	}
}

// What the policy or the machine refuses is said as it is, never as Paperboat being unavailable.
func TestRefusalsPbKnowsItselfAreSaid(t *testing.T) {
	var noReceive, policyOff, noTerminal api.UserMachine
	policyOff.Capabilities.FileReceive.Configured = true
	policyOff.Permissions = []string{}
	for want, err := range map[string]error{
		"not configured to receive files":                                        destinationRefusal(noReceive, ""),
		"The access policy does not let you send files to this machine":          destinationRefusal(policyOff, ""),
		"This machine is not configured to host terminals":                       terminalHostError(noTerminal),
		"Only the team's owner can turn on team variables. Nothing was changed.": errNotTeamOwner,
	} {
		message := commandFailureMessage(err, classifyCommandFailure(err))
		if !strings.Contains(message, want) || strings.Contains(message, "temporarily unavailable") {
			t.Errorf("%v is said as %q, want %q", err, message, want)
		}
	}
}

// A send over a transfer limit says which limit and by how much, and that nothing was sent.
func TestSendOverTheTransferLimitsIsACodedRefusal(t *testing.T) {
	paths := make([]string, 12)
	for i := range paths {
		paths[i] = fmt.Sprintf("/tmp/paperboat-limit-%d", i)
	}
	_, tooMany := filetransfer.Prepare(paths, filetransfer.Limits{MaxBatchFiles: 10})
	cases := map[string]struct {
		err  error
		text string
	}{
		"too many files": {tooMany, "That is 12 files and one send takes at most 10"},
		"large file":     {&filetransfer.LimitError{Scope: filetransfer.LimitFileBytes, Name: "big.bin", Value: 51 << 20, Limit: 50 << 20}, "big.bin is 51 MiB and a single file can be at most 50 MiB"},
		"batch bytes":    {fmt.Errorf("prepare: %w", &filetransfer.LimitError{Scope: filetransfer.LimitBatchBytes, Value: 600 << 20, Limit: 500 << 20}), "total 600 MiB and one send takes at most 500 MiB"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var limit *filetransfer.LimitError
			if !errors.As(tc.err, &limit) {
				t.Fatalf("not a limit error: %v", tc.err)
			}
			failure := classifyCommandFailure(tc.err)
			message := commandFailureMessage(tc.err, failure)
			result := classifyCLIJSONError(tc.err)
			if failure.kind != commandRejected || !strings.Contains(message, tc.text) || !strings.Contains(message, "Nothing was sent") && !strings.Contains(message, "nothing was sent") ||
				result.Code != "file_transfer_limit_exceeded" || result.StateChanged != false || result.Message != message {
				t.Fatalf("kind=%v message=%q json=%+v", failure.kind, message, result)
			}
		})
	}
}

// A team change while the team is suspended directs the user to support in text and JSON.
func TestTeamSuspendedRefusalNamesTheSuspension(t *testing.T) {
	err := &api.APIError{Status: http.StatusConflict, Code: "team_suspended"}
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	result := classifyCLIJSONError(err)
	if message != "This team is suspended. Contact support." || strings.Contains(message, "Refresh it") ||
		result.Code != "team_suspended" || result.Category != "conflict" || result.StateChanged != false || result.Message != message {
		t.Fatalf("message=%q json=%+v", message, result)
	}
}

// A receiver whose disk is full refuses at once and the sender names it, in text and JSON.
func TestSendToAFullDiskNamesTheComputerAndStopsRetrying(t *testing.T) {
	remote := &filetransfer.Error{Code: "insufficient_storage", StatusCode: http.StatusInsufficientStorage, NeededBytes: 20 << 20, FreeBytes: 4 << 20}
	err := destinationStorageFull("laptop", fmt.Errorf("send batch: %w", remote))
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	for _, want := range []string{"laptop has no room for this in its Inbox", "needs 20 MiB, 4 MiB free", "pb inbox set", "Nothing was delivered"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message %q lacks %q", message, want)
		}
	}
	result := classifyCLIJSONError(err)
	if failure.kind != commandRejected || result.Code != "destination_storage_full" || result.StateChanged != false || result.Retryable {
		t.Fatalf("kind=%v json=%+v", failure.kind, result)
	}
	// It ran out of room while receiving (the size was not known up front).
	late := destinationStorageFull("laptop", &filetransfer.Error{Code: "insufficient_storage", StatusCode: http.StatusInsufficientStorage})
	if m := commandFailureMessage(late, classifyCommandFailure(late)); !strings.Contains(m, "ran out of room in its Inbox while receiving") {
		t.Fatalf("late message %q", m)
	}
	other := &filetransfer.Error{Code: "storage_unavailable", StatusCode: http.StatusServiceUnavailable}
	if destinationStorageFull("laptop", other) != error(other) {
		t.Fatal("another failure was converted")
	}
}

// A team policy stricter than the CLI default is reported as the limit that was exceeded.
func TestServerTransferLimitNamesTheExceededLimit(t *testing.T) {
	refusal := &api.APIError{Status: http.StatusRequestEntityTooLarge, Code: "file_transfer_limit_exceeded", Details: map[string]any{"max_batch_files": float64(2)}}
	sources := []filetransfer.Source{{Basename: "a", Reader: strings.NewReader("x")}, {Basename: "b", Reader: strings.NewReader("x")}, {Basename: "c", Reader: strings.NewReader("x")}}
	err := serverTransferLimit(refusal, sources)
	if err == nil || !strings.Contains(commandFailureMessage(err, classifyCommandFailure(err)), "That is 3 files and one send takes at most 2") {
		t.Fatalf("limit = %v", err)
	}
	if serverTransferLimit(&api.APIError{Code: "something_else"}, sources) != nil || serverTransferLimit(refusal, nil) != nil {
		t.Fatal("converted something that is not an exceeded limit")
	}
}

// A send without a destination is a usage error naming --to, not "could not finish the command".
func TestSendWithoutADestinationNamesTheFlag(t *testing.T) {
	missing := localArgumentError("Name the receiving machine with --to <machine> (or set a default with `pb send destination set <machine>`).")
	failure := classifyCommandFailure(missing)
	if failure.kind != commandUsage || !strings.Contains(commandFailureMessage(missing, failure), "--to <machine>") {
		t.Fatalf("kind=%v message=%q", failure.kind, commandFailureMessage(missing, failure))
	}
}

// A receiver whose Inbox file system cannot hold the file refuses at once and the sender names the limit, in text and JSON.
func TestSendOfAFileTheInboxFileSystemCannotHoldNamesTheLimit(t *testing.T) {
	remote := &filetransfer.Error{Code: "file_too_large", StatusCode: http.StatusRequestEntityTooLarge, FileBytes: 4500000000, FileLimit: 1<<32 - 1, FileSystem: "FAT"}
	err := destinationFileTooLarge("usb-laptop", fmt.Errorf("send batch: %w", remote))
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	for _, want := range []string{"usb-laptop keeps its Inbox on a FAT volume", "cannot hold a file over", "pb inbox set", "Nothing was sent"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message %q lacks %q", message, want)
		}
	}
	result := classifyCLIJSONError(err)
	if failure.kind != commandRejected || result.Code != "destination_file_system_limit" || result.StateChanged != false || result.Retryable {
		t.Fatalf("kind=%v json=%+v", failure.kind, result)
	}
	other := &filetransfer.Error{Code: "storage_unavailable", StatusCode: http.StatusServiceUnavailable}
	if destinationFileTooLarge("laptop", other) != error(other) {
		t.Fatal("another failure was converted")
	}
}

// A receiver that cannot write its Inbox for a reason other than room says what its operating system said, in text and JSON.
func TestSendToAnInboxTheReceiverCannotWriteNamesTheOSError(t *testing.T) {
	remote := &filetransfer.Error{Code: "storage_unavailable", StatusCode: http.StatusInsufficientStorage, OSError: "read-only file system"}
	err := destinationStorageFull("usb-laptop", fmt.Errorf("send batch: %w", remote))
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	for _, want := range []string{"usb-laptop could not store the file in its Inbox: read-only file system", "pb inbox set", "Nothing was delivered"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message %q lacks %q", message, want)
		}
	}
	windows := destinationStorageFull("win-box", &filetransfer.Error{Code: "storage_unavailable", StatusCode: http.StatusInsufficientStorage, OSError: "The media is write protected."})
	if message := commandFailureMessage(windows, classifyCommandFailure(windows)); strings.Contains(message, "..") || !strings.Contains(message, "The media is write protected. Nothing was delivered") {
		t.Fatalf("message %q doubles the full stop of the operating system's text", message)
	}
	if result := classifyCLIJSONError(err); failure.kind != commandRejected || result.Code != "destination_cannot_store" || result.Retryable || result.StateChanged != false {
		t.Fatalf("kind=%v json=%+v", failure.kind, result)
	}
	ordinary := &filetransfer.Error{Code: "storage_unavailable", StatusCode: http.StatusServiceUnavailable}
	if destinationStorageFull("laptop", ordinary) != error(ordinary) {
		t.Fatal("a storage failure without an operating system error was converted")
	}
}
