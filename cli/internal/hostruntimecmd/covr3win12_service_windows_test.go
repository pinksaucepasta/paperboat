//go:build windows

package hostruntimecmd

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// The Windows service entry only accepts the exact purge/uninstall operations
// (or the bridge subcommand). Everything else must be refused as a usage
// error before any elevation or uninstall is attempted.
func TestCovR3Win12RunServiceCommandRefusesUnknownOps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, args := range [][]string{nil, {}, {"bogus"}, {"install"}, {"purge", "extra"}, {"uninstall", "extra"}} {
		err := runServiceCommand(ctx, args, strings.NewReader(""), io.Discard, io.Discard)
		if _, usage := err.(serviceUsageError); !usage || err.Error() != "service requires purge" {
			t.Fatalf("args %q: err = %v, want serviceUsageError %q", args, err, "service requires purge")
		}
	}

	// The bridge operation is dispatched to the bridge handler, whose own
	// flag refusal must surface instead of the service usage error.
	err := runServiceCommand(ctx, []string{"bridge"}, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || err.Error() != "service bridge requires request-file, result-file, and cancel-file" {
		t.Fatalf("bridge with no flags: err = %v, want the bridge flag refusal", err)
	}
	if _, usage := err.(serviceUsageError); usage {
		t.Fatalf("bridge with no flags: err = %v, must not be the service usage error", err)
	}
}

// Incomplete bridge flags are refused before leaveRequestDirectory moves the
// working directory and before elevation.Execute is reached.
func TestCovR3Win12RunServiceBridgeRefusesIncompleteFlags(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chdir(original) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "no flags", args: nil},
		{name: "only request file", args: []string{"--request-file", "r"}},
		{name: "missing result file", args: []string{"--request-file", "r", "--cancel-file", "c"}},
		{name: "missing cancel file", args: []string{"--request-file", "r", "--result-file", "s"}},
		{name: "missing request file", args: []string{"--result-file", "s", "--cancel-file", "c"}},
		{name: "extra positional argument", args: []string{"--request-file", "r", "--result-file", "s", "--cancel-file", "c", "extra"}},
		{name: "unknown flag", args: []string{"--bogus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			err = runServiceBridge(ctx, tc.args)
			if err == nil || err.Error() != "service bridge requires request-file, result-file, and cancel-file" {
				t.Fatalf("args %q: err = %v, want the bridge flag refusal", tc.args, err)
			}
			after, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("args %q: working directory moved from %q to %q, want the refusal before leaving the request directory", tc.args, before, after)
			}
		})
	}
}

// runPurgeCommand accepts no arguments; anything else is refused before the
// purge dispatch is reached.
func TestCovR3Win12RunPurgeCommandRefusesArgs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, args := range [][]string{{"--preserve-cli"}, {"extra"}} {
		err := runPurgeCommand(ctx, args, strings.NewReader(""), io.Discard, io.Discard)
		if err == nil || err.Error() != "purge does not accept arguments" {
			t.Fatalf("args %q: err = %v, want %q", args, err, "purge does not accept arguments")
		}
	}
}
