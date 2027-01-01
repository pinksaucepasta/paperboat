package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

// lastSetupFailureFile keeps the latest failed install/sign-in/pairing command (fixed vocabulary only: operation,
// stage, cause class, readiness probe, support reference) so pb doctor can name it after the terminal is gone.
const lastSetupFailureFile = "last-setup-failure.json"

type setupFailureRecord struct {
	At               time.Time `json:"at"`
	Operation        string    `json:"operation"`
	Stage            string    `json:"stage,omitempty"`
	Cause            string    `json:"cause,omitempty"`
	ReadinessProbe   string    `json:"readiness_probe,omitempty"`
	SupportReference string    `json:"support_reference,omitempty"`
}

func recordSetupFailure(directory string, fault errorreport.Fault, now time.Time) error {
	if directory == "" || fault.Operation == "" {
		return nil
	}
	// A failed uninstall may have removed the folder already: it is not made again for this record.
	if _, err := os.Stat(directory); fault.Operation == "uninstall" && err != nil {
		return nil
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	record := setupFailureRecord{At: now.UTC(), Operation: errorreport.Operation(fault.Operation), Stage: fault.Stage, Cause: fault.Cause, ReadinessProbe: errorreport.ReadinessProbe(fault.ReadinessProbe)}
	if supportref.Valid(fault.SupportReference) {
		record.SupportReference = fault.SupportReference
	}
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(directory, lastSetupFailureFile), body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

// setupOperations are the commands whose failure is recorded (capturesSetupFailure) and whose success clears the
// record (main): one list, so a recorded failure can never outlive every later success of its command.
var setupOperations = []string{"login", "pair", "setup", "install", "update", "uninstall"}

func setupOperation(operation string) bool { return slices.Contains(setupOperations, operation) }

// clearSetupFailure removes the record once a setup operation succeeds.
func clearSetupFailure(directory string) {
	if directory != "" {
		_ = os.Remove(filepath.Join(directory, lastSetupFailureFile))
	}
}

// forgetSetupFailure is clearSetupFailure for the command that succeeded. An uninstall removed the folder with the record,
// and looking for it would make the folder again.
func forgetSetupFailure(ctx context.Context, executed *cobra.Command) {
	if executed.Name() == "uninstall" {
		return
	}
	if directory, err := processDiagnosticsDirectory(ctx, executed); err == nil {
		clearSetupFailure(directory)
	}
}

// readSetupFailure returns the recorded failure, validated, or nil.
func readSetupFailure(directory string) *doctorpkg.SetupFailure {
	if directory == "" {
		return nil
	}
	body, err := os.ReadFile(filepath.Join(directory, lastSetupFailureFile))
	if err != nil || len(body) > 4096 {
		return nil
	}
	var record setupFailureRecord
	if json.Unmarshal(body, &record) != nil || record.At.IsZero() || errorreport.Operation(record.Operation) != record.Operation || record.Operation == "command" {
		return nil
	}
	failure := &doctorpkg.SetupFailure{At: record.At, Operation: record.Operation, ReadinessProbe: errorreport.ReadinessProbe(record.ReadinessProbe)}
	if record.Stage != "command" && record.Stage != "unknown" && safeSetupWord(record.Stage) {
		failure.Stage = record.Stage
	}
	if record.Cause != "internal" && errorreport.ValidCause(record.Cause) {
		failure.Cause = record.Cause
	}
	if supportref.Valid(record.SupportReference) {
		failure.SupportReference = record.SupportReference
	}
	return failure
}

func safeSetupWord(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r == '_') {
			return false
		}
	}
	return true
}

// writeLastSetupFailure prints the recorded failure for pb doctor, or nothing.
func writeLastSetupFailure(output io.Writer, failure *doctorpkg.SetupFailure) {
	if failure == nil {
		return
	}
	line := "Last setup failure: pb " + failure.Operation + " at " + failure.At.Local().Format("2006-01-02 15:04")
	if failure.Stage != "" {
		line += ", step " + strings.ReplaceAll(failure.Stage, "_", " ")
	}
	if failure.ReadinessProbe != "" {
		line += ", readiness probe " + strings.ReplaceAll(failure.ReadinessProbe, "_", " ") + " never came up"
	}
	if failure.Cause != "" {
		line += " (" + strings.ReplaceAll(failure.Cause, "_", " ") + ")"
	}
	if failure.SupportReference != "" {
		line += ". Support reference: " + failure.SupportReference
	}
	fmt.Fprintln(output, line+".")
}
