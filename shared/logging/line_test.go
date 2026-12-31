package logging_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type lineSink struct {
	fakeSink
	lines []reporting.Line
	full  bool
}

func (s *lineSink) AdmitLine() bool                 { return !s.full }
func (s *lineSink) CaptureLine(line reporting.Line) { s.lines = append(s.lines, line) }

func TestLinesFromInfoUpGoToTheSink(t *testing.T) {
	sink := &lineSink{}
	bridge := logging.New(sink, logging.Options{})
	defer bridge.Close()
	logger := slog.New(bridge.Handler(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))).With("component", "paperboat-edge", "machine_id", "m")
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	logger.DebugContext(context.Background(), "not this one")
	logger.Info("started", "count", 3, "hostname", "zoe", "support_reference", reference)
	logger.Error("stopped", "error", errors.New("connection refused"))
	sink.full = true
	logger.Warn("nor this one")
	if len(sink.lines) != 2 {
		t.Fatalf("%+v", sink.lines)
	}
	first, second := sink.lines[0], sink.lines[1]
	if first.Level != "info" || first.Message != "started" || first.Reference != reference || len(first.Fields) != 2 || first.Fields["count"] != "3" || first.Fields["component"] != "paperboat-edge" {
		t.Errorf("%+v", first)
	}
	if second.Level != "error" || second.Fields["error"] != "connection refused" || second.Fields["cause"] == "" || second.Fields["error_type"] == "" {
		t.Errorf("%+v", second)
	}
}
