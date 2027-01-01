package diagnostics_test

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func sourceRecorder(t *testing.T, directory string) *diagnostics.Recorder {
	t.Helper()
	recorder, err := diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: directory, OwnerUID: os.Geteuid()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recorder.Close() })
	return recorder
}

// bundleEntry makes a bundle from config and answers one entry of it.
func bundleEntry(t *testing.T, config diagnostics.BundleConfig, name string) string {
	t.Helper()
	root := t.TempDir()
	config.Directory, config.OwnerUID, config.Status = filepath.Join(root, "bugreports"), os.Geteuid(), []byte(`{}`)
	if config.Recorder == nil {
		config.Recorder = sourceRecorder(t, filepath.Join(root, "diagnostics"))
	}
	bundle, err := diagnostics.CreateBundle(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(bundle.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	for _, file := range archive.File {
		if file.Name != name {
			continue
		}
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	return ""
}

func TestTheServicesFailuresAreInTheUsersBundle(t *testing.T) {
	service := sourceRecorder(t, filepath.Join(t.TempDir(), "diagnostics"))
	if err := service.Record("update", "rollback_failed", "error", map[string]string{"cause": "resource_exhausted"}); err != nil {
		t.Fatal(err)
	}
	procdiag.SetFailureSource(service.FailureTail)
	peer := func(_ context.Context, _, item string) (procdiag.Answer, error) { return procdiag.Local(item) }
	data := procdiag.GatherFailures(context.Background(), peer)
	data = append(data, []byte("not an event /home/hostile\n")...)
	got := bundleEntry(t, diagnostics.BundleConfig{ServiceFailures: data}, "service-events.ndjson")
	if !strings.Contains(got, `"rollback_failed"`) || !strings.Contains(got, `"resource_exhausted"`) || strings.Contains(got, "hostile") {
		t.Fatalf("service events:\n%s", got)
	}
}

func TestTheMenuLogKeepsOnlyOurWords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "menu.log")
	if err := os.WriteFile(path, []byte("2027/01/01 10:00:00 Paperboat menu: open /home/hostile-user/file: permission denied\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := bundleEntry(t, diagnostics.BundleConfig{MenuLog: path}, "menu.log.txt")
	if !strings.Contains(got, "2027/01/01 10:00:00 ") || !strings.Contains(got, "permission denied") || strings.Contains(got, "hostile") {
		t.Fatalf("menu log:\n%s", got)
	}
}
