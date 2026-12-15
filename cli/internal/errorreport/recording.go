package errorreport

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// While `pb bugreport --record` records, this machine's pb, daemon and workers trace every operation (the fleet
// default stays DefaultTracesSampleRate), tagged with the bug report's support reference. The window is a short lease
// file in the config directory that every process on the machine reads (Prior art: tailscale's bugreport --record
// marks a window in the same logs everyone writes, cmd/tailscale/cli/bugreport.go): pb renews it while recording
// and removes it when recording ends, on error and on interrupt; if pb is killed or crashes it lapses by itself.
const (
	recordingLeaseTTL   = 30 * time.Second
	recordingRenewEvery = 10 * time.Second
	recordingReadEvery  = time.Second // how often a process looks at the file; start() runs far more often
)

type recordingLease struct {
	Reference string    `json:"reference"`
	Expires   time.Time `json:"expires"`
}

var recordingState struct {
	sync.Mutex
	checked   time.Time
	reference string
	expires   time.Time
}

// recordingLeasePath sits beside the config file, the one place the pb, the daemon and the workers already agree on
// (the telemetry choice is read from it the same way).
func recordingLeasePath() string {
	path, err := config.DefaultPath()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(path), "bugreport-recording.json")
}

// activeRecording is the reference of the recording window this machine is in, or "".
func activeRecording() string {
	if recordingLeasePath() == "" {
		return ""
	}
	recordingState.Lock()
	defer recordingState.Unlock()
	now := time.Now()
	if now.Sub(recordingState.checked) >= recordingReadEvery || recordingState.checked.After(now) {
		recordingState.checked = now
		recordingState.reference, recordingState.expires = "", time.Time{}
		var lease recordingLease
		if raw, err := os.ReadFile(recordingLeasePath()); err == nil && json.Unmarshal(raw, &lease) == nil &&
			supportref.Valid(lease.Reference) && lease.Expires.After(now) && lease.Expires.Before(now.Add(recordingLeaseTTL+time.Second)) {
			recordingState.reference, recordingState.expires = lease.Reference, lease.Expires
		}
	}
	if recordingState.reference != "" && !recordingState.expires.After(now) {
		recordingState.reference = ""
	}
	return recordingState.reference
}

// writeRecordingLease replaces the lease file whole (rename), so a reader never sees half of one.
func writeRecordingLease(reference string) error {
	expires := time.Now().Add(recordingLeaseTTL)
	raw, err := json.Marshal(recordingLease{Reference: reference, Expires: expires})
	if err != nil {
		return err
	}
	path := recordingLeasePath()
	if path == "" {
		return errors.New("no config directory")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".bugreport-recording-*")
	if err != nil {
		return err
	}
	_, writeErr := temporary.Write(raw)
	closeErr := temporary.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(temporary.Name())
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		_ = os.Remove(temporary.Name())
		return err
	}
	recordingState.Lock()
	recordingState.checked, recordingState.reference, recordingState.expires = time.Now(), reference, expires
	recordingState.Unlock()
	return nil
}

// StartRecording opens the recording window for reference and returns the function that closes it (safe to call
// more than once). A reference that is not a support reference, or a config directory that cannot be written, gives
// no window: the bug report still works, only without the extra traces.
func StartRecording(reference string) (stop func()) {
	if !supportref.Valid(reference) || writeRecordingLease(reference) != nil {
		return func() {}
	}
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(recordingRenewEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = writeRecordingLease(reference)
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-finished
			_ = os.Remove(recordingLeasePath())
			recordingState.Lock()
			recordingState.checked, recordingState.reference = time.Time{}, ""
			recordingState.Unlock()
		})
	}
}
