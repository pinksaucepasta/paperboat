package main

import (
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
)

// G-22 (11-30): the host logged "config comparison failed" but the record kept no fields (the message had no owner
// here), so the failed step was lost; "native stream admission refused" lost its reason the same way.
func TestComparisonAndAdmissionFailuresKeepTheirFields(t *testing.T) {
	cases := []struct {
		message string
		pc      uintptr
		attrs   []slog.Attr
		want    map[string]string
	}{
		{"config comparison failed", reflect.ValueOf(server.CredentialStreamAuthorizer).Pointer(),
			[]slog.Attr{slog.String("direction", "accept"), slog.String("step", "load_state"), slog.String("reason", "failed"), slog.String("error_type", "errors.errorString"), slog.String("errno", "13")},
			map[string]string{"direction": "accept", "step": "load_state", "reason": "failed", "error_type": "errors.errorString", "errno": "13"}},
		{"native stream admission refused", reflect.ValueOf((*native.Session).OpenAuthorized).Pointer(),
			[]slog.Attr{slog.String("direction", "dial"), slog.String("reason", "authority_scope"), slog.String("capability", "config_compare")},
			map[string]string{"direction": "dial", "reason": "authority_scope", "capability": "config_compare"}},
	}
	for _, c := range cases {
		record := slog.NewRecord(time.Now(), slog.LevelWarn, c.message, c.pc)
		record.AddAttrs(c.attrs...)
		fields := map[string]string{}
		if !retainReconnectMetadata(record, fields) {
			t.Fatalf("%s: not retained", c.message)
		}
		for k, v := range c.want {
			if fields[k] != v {
				t.Fatalf("%s: field %s = %q, want %q (all: %v)", c.message, k, fields[k], v, fields)
			}
		}
		if _, err := diagnostics.NewEvent(time.Now(), "terminal", "reconnect_transport", "warning", fields); err != nil {
			t.Fatalf("%s: event refused: %v", c.message, err)
		}
	}
}
