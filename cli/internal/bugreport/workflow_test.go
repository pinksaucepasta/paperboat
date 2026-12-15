package bugreport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type failingPrompt struct{ cause error }

func (w failingPrompt) Write([]byte) (int, error) { return 0, w.cause }

func TestRecordingPromptFailureKeepsCauseAndStillEndsRecording(t *testing.T) {
	cause := errors.New("PRIVATE_PROMPT_FAILURE")
	local := &localStub{bundle: testBundle(t, []byte("PK bundle"))}
	result, err := Run(t.Context(), Options{Record: true, Input: bytes.NewReader(nil), Prompt: failingPrompt{cause}, Local: local})
	var stage *StageError
	if !errors.Is(err, cause) || !errors.As(err, &stage) || result.Recorded || !result.BundleCreated || !slices.Equal(local.markers, []string{"start", "end"}) || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("recording lost prompt failure, cleanup or private-message protection")
	}
}

type localStub struct {
	bundle    diagnostics.Bundle
	markers   []string
	endErr    error
	createErr error
	startErr  error
	onMarker  func(phase string)
}

func (s *localStub) RecordBugreportMarker(_ context.Context, phase string) error {
	s.markers = append(s.markers, phase)
	if s.onMarker != nil {
		s.onMarker(phase)
	}
	if phase == "start" && s.startErr != nil {
		return s.startErr
	}
	if phase == "end" {
		return s.endErr
	}
	return nil
}
func (s *localStub) CreateBugreport(context.Context) (diagnostics.Bundle, error) {
	if s.createErr != nil {
		return diagnostics.Bundle{}, s.createErr
	}
	return s.bundle, nil
}

type serverStub struct {
	uploaded []byte
	fail     error
	intent   api.DiagnosticUploadIntentRequest
}

func (s *serverStub) CreateDiagnosticUploadIntent(_ context.Context, _ string, request api.DiagnosticUploadIntentRequest) (api.DiagnosticUploadIntent, error) {
	s.intent = request
	if s.fail != nil {
		return api.DiagnosticUploadIntent{}, s.fail
	}
	return api.DiagnosticUploadIntent{Schema: api.DiagnosticUploadIntentSchemaV1, IntentID: "diag_0123456789abcdef", CorrelationID: request.CorrelationID, State: "pending", ExpiresAt: time.Now().UTC().Add(time.Minute), UploadMethod: "PUT", UploadURL: "https://objects.example.test/upload", UploadHeaders: map[string]string{"Content-Type": "application/zip"}}, nil
}
func (s *serverStub) UploadDiagnosticBundle(_ context.Context, _ api.DiagnosticUploadIntent, reader io.Reader, bytes int64) error {
	if s.fail != nil {
		return s.fail
	}
	s.uploaded, _ = io.ReadAll(reader)
	if int64(len(s.uploaded)) != bytes {
		return errors.New("wrong byte count")
	}
	return nil
}
func (s *serverStub) CompleteDiagnosticUploadIntent(_ context.Context, _ string) (api.DiagnosticUploadIntent, error) {
	if s.fail != nil {
		return api.DiagnosticUploadIntent{}, s.fail
	}
	return api.DiagnosticUploadIntent{Schema: api.DiagnosticUploadIntentSchemaV1, IntentID: "diag_0123456789abcdef", CorrelationID: "support_01234567-89ab-4def-8123-456789abcdef", State: "uploaded", ExpiresAt: time.Now().UTC().Add(time.Minute)}, nil
}

func TestWorkflowRecordsAndUploadsExactBundle(t *testing.T) {
	content := []byte("PK exact bundle")
	local := &localStub{bundle: testBundle(t, content)}
	server := &serverStub{}
	var prompt bytes.Buffer
	var shown Result
	result, err := Run(context.Background(), Options{Record: true, Upload: true, Input: bytes.NewBufferString("\n"), Prompt: &prompt, Local: local, Server: server, BeforeUpload: func(result Result) error { shown = result; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if result.Validate() != nil || !result.Recorded || !result.Uploaded || result.ServerCorrelationID != result.CorrelationID || !slices.Equal(local.markers, []string{"start", "end"}) || !bytes.Equal(server.uploaded, content) || shown.SHA256 == "" || prompt.Len() == 0 {
		t.Fatalf("result=%#v markers=%v uploaded=%q shown=%#v prompt=%q", result, local.markers, server.uploaded, shown, prompt.String())
	}
}

// A client-only failure printed reference X; `pb bugreport` then asks the server to index the bundle
// under X too, so a support lookup of X finds it (the server half is TestSQLRepositoryDiagnosticUploadLifecycle).
func TestUploadIndexesTheBundleUnderItsFailureReferences(t *testing.T) {
	const clientFailure = "support_598bfe61-4113-4390-b17c-a7a0c0bc1858"
	bundle := testBundle(t, []byte("PK bundle with a failure record"))
	bundle.FailureReferences = []string{clientFailure}
	server := &serverStub{}
	if _, err := Run(context.Background(), Options{Upload: true, Input: bytes.NewBuffer(nil), Prompt: io.Discard, Local: &localStub{bundle: bundle}, Server: server}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(server.intent.FailureReferences, []string{clientFailure}) {
		t.Fatalf("upload intent failure references %q, want %q", server.intent.FailureReferences, clientFailure)
	}
}

func TestWorkflowPreservesBundleOnUploadFailure(t *testing.T) {
	local := &localStub{bundle: testBundle(t, []byte("PK bundle"))}
	want := errors.New("storage unavailable")
	result, err := Run(context.Background(), Options{Upload: true, Input: bytes.NewReader(nil), Prompt: io.Discard, Local: local, Server: &serverStub{fail: want}})
	var stage *StageError
	if !errors.As(err, &stage) || !errors.Is(err, want) || result.BundlePath == "" || result.Uploaded {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	if _, statErr := os.Stat(result.BundlePath); statErr != nil {
		t.Fatalf("bundle not preserved: %v", statErr)
	}
}

func TestWorkflowCreatesBundleButReportsEndMarkerFailure(t *testing.T) {
	local := &localStub{bundle: testBundle(t, []byte("PK bundle")), endErr: errors.New("marker failed")}
	result, err := Run(context.Background(), Options{Record: true, Input: bytes.NewBufferString("\n"), Prompt: io.Discard, Local: local})
	var stage *StageError
	if !errors.As(err, &stage) || stage.Stage != "finish reproduction recording" || result.BundlePath == "" || result.Recorded {
		t.Fatalf("result=%#v error=%v", result, err)
	}
}

func testBundle(t *testing.T, content []byte) diagnostics.Bundle {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bugreport-support_01234567-89ab-4def-8123-456789abcdef.zip")
	if err := writeTestBundle(path, content); err != nil {
		t.Fatal(err)
	}
	return diagnostics.Bundle{Schema: diagnostics.BundleSchemaV1, Correlation: "support_01234567-89ab-4def-8123-456789abcdef", CreatedAt: time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC), Path: path, Bytes: int64(len(content)), Categories: []string{"manifest", "recent_events", "redacted_events", "status"}}
}

// Recording traces this computer at 100% (errorreport.StartRecording writes the window next to the config file)
// only while the user reproduces the issue, and never for --local; the window is gone on every way out.
func TestRecordingWindowOpensOnlyForUploadAndClosesOnEveryExit(t *testing.T) {
	for name, tc := range map[string]struct {
		upload, createFails, startFails bool
		openAtEnd                       bool
	}{
		"upload":                         {upload: true, openAtEnd: true},
		"local sends and traces nothing": {openAtEnd: false},
		"start marker fails":             {upload: true, startFails: true},
		"bundle creation fails":          {upload: true, createFails: true, openAtEnd: true},
	} {
		t.Run(name, func(t *testing.T) {
			config := filepath.Join(t.TempDir(), "config.json")
			t.Setenv(localtestroot.EnvName, filepath.Dir(config))
			lease := filepath.Join(statedir.ConfigDir(), "bugreport-recording.json")
			open := func() bool { _, err := os.Stat(lease); return err == nil }
			local := &localStub{bundle: testBundle(t, []byte("PK bundle"))}
			sawOpen := false
			local.onMarker = func(phase string) { sawOpen = sawOpen || phase == "end" && open() }
			if tc.startFails {
				local.startErr = errors.New("daemon unavailable")
			}
			if tc.createFails {
				local.createErr = errors.New("daemon unavailable")
			}
			options := Options{Record: true, Upload: tc.upload, Input: bytes.NewBufferString("\n"), Prompt: io.Discard, Local: local}
			if tc.upload {
				options.Server = &serverStub{}
			}
			ctx := supportref.WithContext(context.Background(), "support_01234567-89ab-4def-8123-456789abcdef")
			_, _ = Run(ctx, options)
			if sawOpen != tc.openAtEnd || open() {
				t.Fatalf("window open while recording=%v (want %v), left behind=%v", sawOpen, tc.openAtEnd, open())
			}
		})
	}
}
