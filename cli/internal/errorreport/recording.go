package errorreport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// While `pb bugreport --record` records, this machine's pb, daemon and workers trace every operation (the fleet
// default stays DefaultTracesSampleRate), tagged with the bug report's support reference. The window is a short lease
// file in the config directory that every process on the machine reads (Prior art: tailscale's bugreport --record
// marks a window in the same logs everyone writes, cmd/tailscale/cli/bugreport.go): pb renews it while recording
// and removes it when recording ends, on error and on interrupt; if pb is killed or crashes it lapses by itself.
// Vars so a test can shorten them.
var (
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

// recordingLeasePath is in the state directory the pb, the daemon and the workers all use for the config file (a
// PAPERBOAT_CONFIG override moves only pb's own copy, so it is not used: the daemon would never see that lease).
func recordingLeasePath() string {
	return filepath.Join(statedir.ConfigDir(), "bugreport-recording.json")
}

// activeRecording is the reference of the recording window this machine is in, or "". The file is read at most once
// per recordingReadEvery per process, outside the lock.
func activeRecording() string {
	now := time.Now()
	recordingState.Lock()
	stale := now.Sub(recordingState.checked) >= recordingReadEvery || recordingState.checked.After(now)
	if !stale {
		defer recordingState.Unlock()
		if recordingState.reference != "" && !recordingState.expires.After(now) {
			return ""
		}
		return recordingState.reference
	}
	recordingState.checked = now // other callers use the cached answer while this one reads
	recordingState.Unlock()
	reference, expires := "", time.Time{}
	var lease recordingLease
	if raw, err := os.ReadFile(recordingLeasePath()); err == nil && json.Unmarshal(raw, &lease) == nil &&
		supportref.Valid(lease.Reference) && lease.Expires.After(now) && lease.Expires.Before(now.Add(recordingLeaseTTL+time.Second)) {
		reference, expires = lease.Reference, lease.Expires
	}
	recordingState.Lock()
	defer recordingState.Unlock()
	if recordingState.checked.Equal(now) { // not reset by a StartRecording or stop that ran meanwhile
		recordingState.reference, recordingState.expires = reference, expires
	}
	return recordingState.reference
}

// retryBriefly repeats op a few times: on Windows a rename or removal fails while a process has the lease open for
// its once-a-second read, which lasts microseconds.
func retryBriefly(op func() error) (err error) {
	for range 5 {
		if err = op(); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

// writeRecordingLease replaces the lease file whole (rename), so a reader never sees half of one.
func writeRecordingLease(reference string) error {
	expires := time.Now().Add(recordingLeaseTTL)
	raw, err := json.Marshal(recordingLease{Reference: reference, Expires: expires})
	if err != nil {
		return err
	}
	path := recordingLeasePath()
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
	if err := retryBriefly(func() error { return os.Rename(temporary.Name(), path) }); err != nil {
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
			remove := func() error {
				if err := os.Remove(recordingLeasePath()); !os.IsNotExist(err) {
					return err
				}
				return nil
			}
			if retryBriefly(remove) != nil {
				// Could not delete (held open): expire it in place so the window still ends now.
				_ = os.WriteFile(recordingLeasePath(), []byte(`{}`), 0o600)
			}
			recordingState.Lock()
			recordingState.checked, recordingState.reference = time.Time{}, ""
			recordingState.Unlock()
		})
	}
}
