package reporting

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
)

const lineReference = "support_01234567-89ab-4def-8123-456789abcdef"

func TestALineHoldsOnlyItsAllowedFields(t *testing.T) {
	line, ok := Line{Level: "warn", Message: "relay admission refused for zoe@example.test from 203.0.113.9", Reference: lineReference, Fields: map[string]string{
		"status": "503", "route": "GET /v1/machines/{id}", "duration_ms": "12", "retry_in": "1m30s", "reason": "shutdown", "version": "2026.12.31.1",
		"machine_id": "machine_1", "name": "zoe", "address": "203.0.113.9", "remote_addr": "203.0.113.9:4", "path": "/secret", "email": "zoe@example.test",
		"kind": "zoe's laptop", "state": "203.0.113.9", "code": "laptop.example.test", "count": "203.0.113.9",
		"error": `dial tcp 203.0.113.9:443: open /home/zoe/key: connection refused`,
	}}.Clean()
	if !ok {
		t.Fatal("refused")
	}
	for _, name := range []string{"status", "route", "duration_ms", "retry_in", "reason", "version", "error"} {
		if line.Fields[name] == "" {
			t.Error("lost", name)
		}
	}
	if len(line.Fields) != 7 || line.Reference != lineReference {
		t.Error(line.Fields)
	}
	for _, private := range []string{"zoe", "203.0.113.9", "example.test", "laptop"} {
		if strings.Contains(line.Message+line.Fields["error"], private) {
			t.Errorf("%q is in %q and %q", private, line.Message, line.Fields["error"])
		}
	}
	for _, bad := range []Line{{Level: "warn"}, {Level: "loud", Message: "started"}, {Level: "info", Message: strings.Repeat("started ", 50)}} {
		if _, ok := bad.Clean(); ok {
			t.Errorf("taken: %+v", bad)
		}
	}
	for _, attr := range []slog.Attr{slog.Any("reason", errors.New("zoe")), slog.Time("status", time.Now()), slog.String("machine_id", "m"), slog.String("error", "x")} {
		if got := LineField(attr); got != "" {
			t.Errorf("%s: %q", attr.Key, got)
		}
	}
	if LineField(slog.Duration("took", 1500*time.Millisecond)) != "1.5s" || LineField(slog.Bool("draining", true)) != "true" {
		t.Error("a duration or a truth value is lost")
	}
}

func TestCleanLogDropsWhatTheSDKAdds(t *testing.T) {
	log := CleanLog(&sentry.Log{Level: sentry.LogLevelError, Body: "connection refused", Attributes: map[string]attribute.Value{
		"sentry.server.address": attribute.StringValue("zoes-host"), "status": attribute.StringValue("502"), "support_reference": attribute.StringValue(lineReference),
	}}, map[string]attribute.Value{"component": attribute.StringValue("paperboat-relay")})
	if log == nil || log.Body != "connection refused "+lineReference || len(log.Attributes) != 3 || log.Attributes["component"].AsString() != "paperboat-relay" || log.Severity != sentry.LogSeverityError {
		t.Fatalf("%+v", log)
	}
}

var (
	logCall   = regexp.MustCompile(`(?:slog|[lL]og|[lL]ogger|[lL]ogger\(\))\.(?:Info|Warn|Error)(?:Context\(\s*[^,"\n]+,|\()\s*"((?:[^"\\]|\\.)*)"((?:[^()\n]|\([^()\n]*\)|\n)*)\)`)
	logField  = regexp.MustCompile(`"([a-z][a-z0-9_]*)",\s*([^",]+)`)
	personal  = regexp.MustCompile(`(?i)e-?mail|hostname|\.Host\b|addr|\bip\b|url|\.path|token|secret|password|displayname|username|\.Error\(\)`)
	mustStand = regexp.MustCompile(`[A-Za-z]`)
)

// The log calls of the programs that send lines: their messages leave as they were written, and no allowed field gets what
// belongs to a person.
func TestTheProgramsRealLogCalls(t *testing.T) {
	calls := 0
	for _, module := range []string{"server", "edge", "relay", "shared"} {
		err := filepath.WalkDir(filepath.Join("..", "..", module), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, call := range logCall.FindAllStringSubmatch(string(source), -1) {
				calls++
				line, ok := Line{Level: "info", Message: call[1]}.Clean()
				if mustStand.MatchString(call[1]) && (!ok || line.Message != call[1]) {
					t.Errorf("%s: the message %q leaves as %q; write it in plain words, then run tools/checks/error_words.py", path, call[1], line.Message)
				}
				for _, field := range logField.FindAllStringSubmatch(call[2], -1) {
					if lineFields[field[1]] != nil && field[1] != "error" && personal.MatchString(field[2]) {
						t.Errorf("%s: %q: the field %s may leave the machine and gets %s", path, call[1], field[1], field[2])
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls < 100 {
		t.Fatalf("found only %d log calls", calls)
	}
}
