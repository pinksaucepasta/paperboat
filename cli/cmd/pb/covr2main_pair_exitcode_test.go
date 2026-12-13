package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// A bootstrap failure under --json keeps the bootstrap's own exit code: the JSON carries the curated
// runtime line, and the process code is that line's code (3), not the generic 1.
func TestCovR2MainPairJSONFailurePreservesBootstrapExitCode(t *testing.T) {
	// The preflight probe accepts any answer that is not a 200/404 console response, so pairing
	// reaches the (faked) bootstrap on this local server without any outside network.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	reached := false
	ctx := withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.pairBootstrap = func(_ context.Context, _ []string, _ io.Reader, _, errOut io.Writer) int {
			reached = true
			_, _ = fmt.Fprintln(errOut, "pb: This enrollment was already used.")
			return 3
		}
	})
	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"pair", "--server", server.URL, "--enrollment-token", "pbe_covr2main_test", "--state-root", filepath.Join(t.TempDir(), "runtime"), "--json"}, &stdout, &stderr)
	if !reached {
		t.Fatalf("pairBootstrap never ran: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if code != 3 {
		t.Fatalf("exit code=%d, want the bootstrap code 3, not generic 1: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var envelope struct {
		SchemaVersion string        `json:"schema_version"`
		OK            bool          `json:"ok"`
		Error         *cliJSONError `json:"error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not one JSON envelope: %v: %q", err, stdout.String())
	}
	if envelope.SchemaVersion != "1.0" || envelope.OK || envelope.Error == nil {
		t.Fatalf("envelope=%+v, want one failure envelope", envelope)
	}
	if envelope.Error.Message != "This enrollment was already used." {
		t.Fatalf("message=%q, want the curated bootstrap line without its pb: prefix", envelope.Error.Message)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr=%q, want empty in JSON mode", stderr.String())
	}
}
