package reporting

import (
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
)

func TestSafeSourceFile(t *testing.T) {
	longRepoPath := "github.com/pinksaucepasta/paperboat/" + strings.Repeat("deep/", 26) + "errors.go"
	cases := []struct {
		name  string
		in    string
		want  string
		valid bool
	}{
		{"empty", "", "", false},
		{"basename", "errors.go", "errors.go", true},
		{"repo trimpath", "github.com/pinksaucepasta/paperboat/server/internal/httpapi/errors.go", "server/internal/httpapi/errors.go", false},
		{"repo relative canonical", "server/internal/httpapi/errors.go", "server/internal/httpapi/errors.go", true},
		{"other module trimpath drops version", "github.com/jackc/pgx/v5@v5.7.2/pgconn/pgconn.go", "github.com/jackc/pgx/v5/pgconn/pgconn.go", false},
		{"other module canonical", "github.com/jackc/pgx/v5/pgconn/pgconn.go", "github.com/jackc/pgx/v5/pgconn/pgconn.go", true},
		{"stdlib trimpath", "net/http/server.go", "net/http/server.go", true},
		{"unix home path", "/home/alice/paperboat/server/internal/httpapi/errors.go", "errors.go", false},
		{"mac home mod path", "/Users/alice/go/pkg/mod/github.com/foo/bar@v1.0.0/baz.go", "baz.go", false},
		{"windows absolute path", `C:\Users\alice\paperboat\server\internal\httpapi\errors.go`, "errors.go", false},
		{"windows drive relative path", "C:errors.go", "errors.go", false},
		{"windows unc path", `\\host\share\paperboat\errors.go`, "errors.go", false},
		{"leading slash", "/server/internal/httpapi/errors.go", "errors.go", false},
		{"trailing slash", "server/internal/httpapi/", "", false},
		{"parent traversal prefix", "../secret/errors.go", "errors.go", false},
		{"parent traversal middle", "server/internal/../httpapi/errors.go", "errors.go", false},
		{"double dot in filename", "server/internal/a..b.go", "", false},
		{"double dot only", "..", "", false},
		{"dot segment", "server/./errors.go", "errors.go", false},
		{"empty segment", "server//errors.go", "errors.go", false},
		{"tilde home path", "~/paperboat/errors.go", "errors.go", false},
		{"unsafe chars", "alice@example.com/errors.go", "alice/errors.go", false},
		{"over length falls back to base", longRepoPath, "errors.go", false},
		{"backslash relative not canonical", `server\internal\httpapi\errors.go`, "server/internal/httpapi/errors.go", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SafeSourceFile(tc.in); got != tc.want {
				t.Errorf("SafeSourceFile(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got := ValidSourceFile(tc.in); got != tc.valid {
				t.Errorf("ValidSourceFile(%q) = %v, want %v", tc.in, got, tc.valid)
			}
		})
	}
}

func TestSanitizersAcceptRepoPathsAndRejectUnsafeSourceFiles(t *testing.T) {
	ref := "support_01234567-89ab-4def-8123-456789abcdef"
	const repoPath = "server/internal/httpapi/errors.go"

	frame := safeFrame(sentry.Frame{
		Function: "github.com/pinksaucepasta/paperboat/server/internal/httpapi.writeMachineProofFailure",
		Filename: "github.com/pinksaucepasta/paperboat/server/internal/httpapi/errors.go",
		Lineno:   136,
	})
	if frame.Filename != repoPath {
		t.Fatalf("safeFrame filename = %q, want %q", frame.Filename, repoPath)
	}

	makeEvent := func(file string) *sentry.Event {
		return &sentry.Event{
			Tags: map[string]string{
				"support_reference": ref, "operation": "service_lifecycle", "stage": "serve",
				"code": "service_failed", "cause": "internal", "error_type": "error", "outcome": "failed",
				"source_file": file, "source_function": "httpapi.writeMachineProofFailure", "source_line": "136",
			},
		}
	}
	if clean := sanitizeEnvironment(makeEvent(repoPath), "paperboat-relay", "dev", "test"); clean == nil || clean.Tags["source_file"] != repoPath {
		t.Fatalf("sanitizeEnvironment dropped repo path: %+v", clean)
	}
	for _, bad := range []string{"/home/alice/errors.go", "../errors.go", "github.com/pinksaucepasta/paperboat/server/errors.go"} {
		if clean := sanitizeEnvironment(makeEvent(bad), "paperboat-relay", "dev", "test"); clean != nil {
			t.Errorf("sanitizeEnvironment accepted %q", bad)
		}
	}

	makeLog := func(file string) *sentry.Log {
		return &sentry.Log{
			Attributes: map[string]attribute.Value{
				"operation":         attribute.StringValue("service_lifecycle"),
				"outcome":           attribute.StringValue("failed"),
				"code":              attribute.StringValue("service_failed"),
				"stage":             attribute.StringValue("serve"),
				"cause":             attribute.StringValue("internal"),
				"error_type":        attribute.StringValue("error"),
				"support_reference": attribute.StringValue(ref),
				"source_file":       attribute.StringValue(file),
				"source_function":   attribute.StringValue("httpapi.writeMachineProofFailure"),
				"source_line":       attribute.StringValue("136"),
			},
		}
	}
	if clean := sanitizeLog(makeLog(repoPath), "paperboat-relay", "dev", "test"); clean == nil || attributeString(clean.Attributes, "source_file") != repoPath {
		t.Fatalf("sanitizeLog dropped repo path: %+v", clean)
	}
	if clean := sanitizeLog(makeLog("/home/alice/errors.go"), "paperboat-relay", "dev", "test"); clean != nil {
		t.Fatal("sanitizeLog accepted absolute path")
	}

	makeTx := func(file string) *sentry.Event {
		return &sentry.Event{
			Transaction: "service_lifecycle",
			Tags: map[string]string{
				"outcome": "failed", "code": "service_failed", "source_file": file,
				"source_function": "httpapi.writeMachineProofFailure", "source_line": "136",
			},
		}
	}
	if clean := sanitizeTransaction(makeTx(repoPath), "paperboat-relay", "dev", "test"); clean == nil || clean.Tags["source_file"] != repoPath {
		t.Fatalf("sanitizeTransaction dropped repo path: %+v", clean)
	}
	if clean := sanitizeTransaction(makeTx("../errors.go"), "paperboat-relay", "dev", "test"); clean != nil {
		t.Fatal("sanitizeTransaction accepted traversal path")
	}
}
