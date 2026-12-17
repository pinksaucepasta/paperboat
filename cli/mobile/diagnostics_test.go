//go:build linux

package mobile

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// diagnosticsServer is the control plane's diagnostic-upload endpoints plus discovery; it keeps the bundle it got.
type diagnosticsServer struct {
	correlation string
	uploaded    []byte
	rejectPut   bool
	privacyURL  string
}

func (d *diagnosticsServer) handle(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		write := func(status int, value any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
		}
		intent := func(state string) map[string]any {
			out := map[string]any{"schema": "paperboat.diagnostic-upload-intent/v1", "intent_id": "diag_1", "correlation_id": d.correlation, "state": state,
				"expires_at": time.Now().UTC().Add(time.Minute).Format(time.RFC3339)}
			if state == "pending" {
				out["upload_method"], out["upload_url"] = "PUT", "https://upload.example.test/object"
				out["upload_headers"] = map[string]string{"Content-Type": "application/zip"}
			}
			return out
		}
		switch r.URL.Path {
		case "/v1/diagnostic-upload-intents":
			var request struct {
				CorrelationID string `json:"correlation_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			d.correlation = request.CorrelationID
			write(http.StatusCreated, intent("pending"))
		case "/object":
			if d.rejectPut {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			d.uploaded, _ = io.ReadAll(r.Body)
		case "/v1/diagnostic-upload-intents/diag_1/complete":
			write(http.StatusOK, intent("uploaded"))
		case "/v1/client-configuration":
			write(http.StatusOK, map[string]any{"version": "1", "machines_url": "https://console.example.test/machines", "privacy_url": d.privacyURL})
		default:
			http.NotFound(w, r)
		}
	}
}

// startRecording makes the core record its failures; the process's recorder is put back when the test ends.
func startRecording(t *testing.T, c *Core) {
	t.Helper()
	c.startDiagnostics()
	t.Cleanup(func() {
		recording.mu.Lock()
		defer recording.mu.Unlock()
		recording.restore()
		_ = recording.recorder.Close()
		recording.recorder, recording.restore = nil, nil
	})
}

func bundleEvents(t *testing.T, bundle []byte) string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(bundle), int64(len(bundle)))
	if err != nil {
		t.Fatalf("the upload is not a bundle: %v", err)
	}
	for _, file := range archive.File {
		if file.Name == "recent-events.ndjson" {
			reader, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			body, _ := io.ReadAll(reader)
			return string(body)
		}
	}
	t.Fatal("the bundle has no recent events")
	return ""
}

// "Report a problem" sends the failures the app recorded in the same redacted bundle pb sends, answers the support
// reference the upload was filed under, and keeps no copy on the device.
func TestReportSendUploadsTheRecordedFailuresAndKeepsNoCopy(t *testing.T) {
	defer errorreport.Install(errorreport.NewReporterOn(&sentEvents{}))()
	server := &diagnosticsServer{}
	c, _ := apiCore(t, server.handle(t))
	startRecording(t, c)
	failed := c.shown("inbox", failure("server", "Paperboat could not list the Inbox.", syscall.EIO))
	if failed.reference == "" {
		t.Fatal("the failure shown has no reference")
	}

	result, err := c.reportSend(arguments{})
	if err != nil {
		t.Fatal(err)
	}
	reference, _ := result.(map[string]any)["reference"].(string)
	if reference == "" || reference != server.correlation {
		t.Fatalf("reference = %q, want the bundle's %q", reference, server.correlation)
	}
	if events := bundleEvents(t, server.uploaded); !strings.Contains(events, failed.reference) {
		t.Fatalf("the failure the person was shown (%s) is not in the bundle: %q", failed.reference, events)
	}
	if left, _ := os.ReadDir(filepath.Join(c.dataDir, bundleDirectory)); len(left) != 0 {
		t.Fatalf("%d bundle file(s) kept on the device", len(left))
	}
}

func codeOf(err error) string {
	var shown *userError
	if !asUserError(err, &shown) {
		return ""
	}
	return shown.code
}

// A report that cannot reach the server says so and leaves no copy; a signed-out device is told to sign in rather
// than shown a network error.
func TestReportSendFailuresSayWhatToDo(t *testing.T) {
	server := &diagnosticsServer{rejectPut: true}
	c, _ := apiCore(t, server.handle(t))
	startRecording(t, c)
	_, err := c.reportSend(arguments{})
	if code := codeOf(err); code != "network" {
		t.Errorf("a refused upload = %q (%v), want network", code, err)
	}
	if left, _ := os.ReadDir(filepath.Join(c.dataDir, bundleDirectory)); len(left) != 0 {
		t.Errorf("%d bundle file(s) kept after a failed upload", len(left))
	}
	signedOut := testCore(t)
	startRecording(t, signedOut)
	if _, err := signedOut.reportSend(arguments{}); codeOf(err) != "signed_out" {
		t.Errorf("signed out = %q (%v), want signed_out", codeOf(err), err)
	}
}

func about(t *testing.T, c *Core) map[string]any {
	t.Helper()
	info, err := c.aboutInfo(arguments{})
	if err != nil {
		t.Fatal(err)
	}
	return info.(map[string]any)
}

// The privacy policy address is the server's (discovery), never the app's; a server that publishes none, or a
// discovery that cannot be asked, is said so and not guessed.
func TestAboutInfoTakesThePrivacyAddressFromDiscovery(t *testing.T) {
	server := &diagnosticsServer{privacyURL: "https://site.example.test/legal/privacy/"}
	c, _ := apiCore(t, server.handle(t))
	if shown := about(t, c); shown["privacyUrl"] != "https://site.example.test/legal/privacy/" || shown["privacyError"] != nil || shown["commit"] == "" {
		t.Fatalf("about = %v", shown)
	}
	server.privacyURL = ""
	if shown := about(t, c); shown["privacyUrl"] != "" || shown["privacyError"] != nil {
		t.Fatalf("a server without a policy address = %v", shown)
	}
	if shown := about(t, testCore(t)); shown["privacyUrl"] != "" || shown["privacyError"] == nil || shown["commit"] == "" {
		t.Fatalf("signed out = %v", shown)
	}
}
