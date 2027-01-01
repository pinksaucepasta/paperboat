// Package diagnosticstest captures what a test's code logs and reports, as a bug report bundle would hold it.
package diagnosticstest

import (
	"archive/zip"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// Capture records the default logger's lines and the reported faults until the test ends. The returned function makes
// the bundle and answers its events.ndjson.
func Capture(t testing.TB) func() string {
	t.Helper()
	directory := t.TempDir()
	recorder, err := diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: filepath.Join(directory, "diagnostics"), OwnerUID: os.Geteuid()})
	if err != nil {
		t.Fatal(err)
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(diagnostics.LogHandler{Recorder: recorder, Component: "paperboat-daemon"}))
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { _ = recorder.RecordFault(fault) })
	t.Cleanup(func() {
		restore()
		slog.SetDefault(previous)
		_ = recorder.Close()
	})
	return func() string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := diagnosticlog.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		bundle, err := diagnostics.CreateBundle(ctx, diagnostics.BundleConfig{Directory: filepath.Join(directory, "bugreports"), OwnerUID: os.Geteuid(), Recorder: recorder, Status: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		archive, err := zip.OpenReader(bundle.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer archive.Close()
		var events strings.Builder
		for _, file := range archive.File {
			if file.Name != "events.ndjson" {
				continue
			}
			reader, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(&events, reader)
			_ = reader.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		return events.String()
	}
}

// Wants fails the test for each of parts that no single event of events holds together with the others.
func Wants(t testing.TB, events string, parts ...string) {
	t.Helper()
	for _, line := range strings.Split(events, "\n") {
		found := true
		for _, part := range parts {
			found = found && strings.Contains(line, part)
		}
		if found {
			t.Log(line)
			return
		}
	}
	t.Fatalf("no event holds all of %q in:\n%s", parts, events)
}
