//go:build linux

package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/bugreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// Report a problem: the same redacted diagnostic bundle `pb bugreport` uploads (internal/bugreport.Run), made from the
// failures this app recorded, sent with the signed-in account, and answered with the support reference the person
// quotes. Prior art for a report path in a VPN app: the references' log viewers export or share a log
// (WireGuard LogViewerActivity.kt:114-149, Mullvad ViewLogsScreen.kt:83-109, NetBird TroubleshootFragment.java:236-325);
// Paperboat sends the bundle to support instead, so there is no file for the person to hand around.

const (
	// bundleTimeout bounds making and uploading one bundle.
	bundleTimeout = 90 * time.Second
	// diagnosticsDirectory holds the recorded failures; bundleDirectory the bundle being sent (removed after).
	diagnosticsDirectory = "diagnostics"
	bundleDirectory      = "bugreports"
)

// recording is the process-wide recorder of this app's failures: the core is reopened on sign-out and server change,
// and the failures before that are still what support needs.
var recording struct {
	mu       sync.Mutex
	owner    *Core // the core that started it: only that core stops it
	recorder *diagnostics.Recorder
	restore  func()
}

// startDiagnostics records every failure the core reports (errorreport fault observer, as pb's process diagnostics do:
// cmd/pb/process_diagnostics.go:79) into a bounded ring under dataDir. A core opened again replaces the earlier one's
// recorder and keeps its history, because both write the same directory.
func (c *Core) startDiagnostics() {
	recording.mu.Lock()
	defer recording.mu.Unlock()
	if recording.restore != nil {
		recording.restore()
	}
	if recording.recorder != nil {
		_ = recording.recorder.Close()
	}
	recorder, err := diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: filepath.Join(c.dataDir, diagnosticsDirectory), OwnerUID: os.Geteuid()})
	if err != nil { // the report then carries this run's failures only, and its manifest says persistence was unavailable
		recorder = diagnostics.NewMemoryRecorder()
	}
	recording.owner, recording.recorder = c, recorder
	recording.restore = errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { _ = recorder.RecordFault(fault) })
}

// stopDiagnostics ends the recording this core started (Close); a core opened since keeps its own.
func (c *Core) stopDiagnostics() {
	recording.mu.Lock()
	defer recording.mu.Unlock()
	if recording.owner != c {
		return
	}
	recording.restore()
	_ = recording.recorder.Close()
	recording.owner, recording.recorder, recording.restore = nil, nil, nil
}

func (c *Core) diagnosticsRecorder() *diagnostics.Recorder {
	recording.mu.Lock()
	defer recording.mu.Unlock()
	return recording.recorder
}

// bundleMaker adapts the app's recorder to bugreport.Local: nothing is recorded in a reproduction window here.
type bundleMaker struct {
	create func(context.Context) (diagnostics.Bundle, error)
}

func (bundleMaker) RecordBugreportMarker(context.Context, string) error { return nil }
func (b bundleMaker) CreateBugreport(ctx context.Context) (diagnostics.Bundle, error) {
	return b.create(ctx)
}

// reportSend makes the bundle, uploads it and answers {"reference"}: the support reference of the upload. It needs
// the signed-in account (the upload is authorized by it).
func (c *Core) reportSend(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	recorder := c.diagnosticsRecorder()
	if recorder == nil {
		return nil, failure("internal", "Paperboat is not recording problems on this device. Restart the app and try again.", nil)
	}
	client, err := c.unscopedClient(s)
	if err != nil {
		return nil, err
	}
	status, err := json.Marshal(map[string]any{"component": "paperboat-mobile", "platform": "android", "version": buildinfo.Version, "commit": buildinfo.Commit, "vpn": c.vpnState()["state"]})
	if err != nil {
		return nil, failure("internal", "Paperboat could not prepare the report. Try again.", err)
	}
	ctx, cancel := context.WithTimeout(supportref.WithContext(c.lifetime, supportref.New()), bundleTimeout)
	defer cancel()
	var bundlePath string
	result, err := bugreport.Run(ctx, bugreport.Options{
		Upload: true, Input: strings.NewReader(""), Prompt: io.Discard, Server: client,
		Local: bundleMaker{create: func(ctx context.Context) (diagnostics.Bundle, error) {
			bundle, err := diagnostics.CreateBundle(ctx, diagnostics.BundleConfig{Directory: filepath.Join(c.dataDir, bundleDirectory), OwnerUID: os.Geteuid(), Recorder: recorder, Status: status})
			bundlePath = bundle.Path
			return bundle, err
		}},
	})
	if bundlePath != "" { // sent or not, the copy on this device is not kept: a retry makes a new one
		_ = os.Remove(bundlePath)
	}
	if err != nil {
		var stage *bugreport.StageError
		if result.Uploaded { // only closing the local copy failed: the report is with support, a retry would send it twice
			return map[string]any{"reference": result.ServerCorrelationID}, nil
		}
		if errors.As(err, &stage) && stage.Stage == "create local bundle" { // the bundle was not made: not a network failure
			return nil, failure("internal", "Paperboat could not prepare the report. Free some storage on this device and try again.", err)
		}
		return nil, apiFailure("Paperboat could not send the report", err)
	}
	return map[string]any{"reference": result.ServerCorrelationID}, nil
}

// aboutInfo is what the About page shows besides the app's own version: the core's source revision, and the privacy
// policy address from the server's discovery answer (never a built-in domain; "" when the server publishes none).
// When discovery cannot be asked, "privacyError" says why, so the page offers a retry instead of hiding the policy.
func (c *Core) aboutInfo(arguments) (any, error) {
	info := map[string]any{"commit": buildinfo.Commit, "privacyUrl": ""}
	var err error
	info["privacyUrl"], err = c.privacyURL()
	if err != nil {
		var shown *userError
		if !errors.As(err, &shown) {
			shown = apiFailure("Paperboat could not load the privacy policy address", err).(*userError)
		}
		info["privacyError"] = shown.text()
	}
	return info, nil
}

// privacyURL asks the server's discovery answer for the policy address, account-wide: it needs no workspace.
func (c *Core) privacyURL() (string, error) {
	s, err := c.currentSession()
	if err != nil {
		return "", err
	}
	client, err := c.unscopedClient(s)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return "", err
	}
	return publicURL(configuration.PrivacyURL), nil
}
