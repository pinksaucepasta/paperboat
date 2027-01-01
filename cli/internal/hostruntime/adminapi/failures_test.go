//go:build linux || darwin

package adminapi

import (
	"archive/zip"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// bundleEntries records one warning of this process's own, makes a bug report with what the admin socket answers and
// returns its entries.
func bundleEntries(t *testing.T) map[string]string {
	t.Helper()
	root := t.TempDir()
	recorder := failureRecorder(t, filepath.Join(root, "user"), "users_own")
	bundle, err := diagnostics.CreateBundle(context.Background(), diagnostics.BundleConfig{Directory: filepath.Join(root, "bugreports"), OwnerUID: os.Geteuid(),
		Recorder: recorder, Status: []byte(`{}`), ServiceFailures: procdiag.GatherFailures(context.Background(), Failures)})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(bundle.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	entries := map[string]string{}
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[file.Name] = string(data)
	}
	return entries
}

func failureRecorder(t *testing.T, directory, code string) *diagnostics.Recorder {
	t.Helper()
	recorder, err := diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: directory, OwnerUID: os.Geteuid()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recorder.Close() })
	if err := recorder.Record("update", code, "error", map[string]string{"cause": "resource_exhausted"}); err != nil {
		t.Fatal(err)
	}
	return recorder
}

func TestTheServicesFailuresAreInTheUsersBugReport(t *testing.T) {
	service := failureRecorder(t, filepath.Join(t.TempDir(), "root"), "service_own")
	procdiag.SetFailureSource(service.FailureTail)
	t.Cleanup(func() {
		procdiag.SetFailureSource(func(context.Context) ([]byte, error) { return nil, nil })
	})
	serveForTest(t, func(net.Conn) (Role, error) { return RoleUser, nil }, &fakeSupervisor{})
	got := bundleEntries(t)
	if !strings.Contains(got["service-events.ndjson"], "service_own") || strings.Contains(got["service-events.ndjson"], "users_own") ||
		!strings.Contains(got["events.ndjson"], "users_own") {
		t.Fatalf("service events %q, events %q", got["service-events.ndjson"], got["events.ndjson"])
	}
}

// A container or user mode has no paperboatd: nothing answers, and the report is made without it.
func TestABugReportIsMadeWithoutPaperboatd(t *testing.T) {
	previous := dialAdmin
	t.Cleanup(func() { dialAdmin = previous })
	dialAdmin = func(context.Context) (net.Conn, error) { return nil, ErrUnavailable }
	got := bundleEntries(t)
	if _, there := got["service-events.ndjson"]; there || !strings.Contains(got["events.ndjson"], "users_own") {
		t.Fatalf("entries %v", got)
	}
}
