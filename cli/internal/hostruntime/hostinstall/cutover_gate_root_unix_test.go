//go:build linux || darwin

package hostinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

// Regression guard for the update gate (test Mac 12-01: a candidate whose hostd exited at once was committed and
// reported ok). It drives the real commit decision of a cutover (commitUnixCutover, the tail of installWithIntent)
// through the real gate (unixInstallGate) against real protected install state, for both update intents and three
// candidates: hostd dies, daemon stays degraded, healthy. Only the native hostd inspection and the local health
// answer are faked. Runs as root (the CI step "cli tests that need root").
func TestCutoverCommitsOnlyThroughTheUpdateGate(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected install transaction requires root")
	}
	baselineDaemon := updated.UnixParticipantProbe{Running: true, Version: "previous", UpdaterVersion: "dev-a", State: "ready", Machines: 1}
	for _, intent := range []unixInstallIntent{unixPreparedUpdate, unixSuppliedInstall} {
		for _, candidate := range []struct {
			name      string
			hostd     *fakeBaselineHostd
			daemon    string
			wantError error
		}{
			{"hostd dies", &fakeBaselineHostd{registered: true}, "ready", errCandidateHostdDown},
			{"daemon stays degraded", &fakeBaselineHostd{registered: true, running: true}, "degraded", updated.ErrParticipantReadiness},
			{"healthy", &fakeBaselineHostd{registered: true, running: true}, "ready", nil},
		} {
			t.Run(intentName(intent)+"/"+candidate.name, func(t *testing.T) {
				paths, request, journal := rootCutoverFixture(t)
				withFakeBaselineHostd(t, candidate.hostd)
				withShortCandidateGate(t, nil)
				daemon := updated.UnixParticipantProbe{Running: true, Version: request.Source.Version, UpdaterVersion: request.Source.Version, State: candidate.daemon, Machines: 1}
				daemonCheck := func(context.Context) error {
					_, err := updated.ClassifyParticipant(daemon, request.Source.Version, baselineDaemon, true)
					return err
				}
				carrierServes := func(context.Context) error { return nil }
				validate := func(ctx context.Context) error {
					return unixInstallGate(ctx, request, paths, false, daemonCheck, carrierServes)
				}
				err := commitUnixCutover(context.Background(), intent, request, paths, false, journal, validate)
				metadata, readErr := os.ReadFile(paths.metadata)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if candidate.wantError != nil {
					if !errors.Is(err, candidate.wantError) {
						t.Fatalf("committed or failed for another reason: %v", err)
					}
					if intent == unixSuppliedInstall && !errors.Is(err, ErrUpdateNotReady) {
						t.Fatalf("supplied update failure is not reported as not ready: %v", err)
					}
					if !bytes.Equal(metadata, []byte("previous installation")) {
						t.Fatalf("the failed candidate was recorded as installed: %s", metadata)
					}
					return
				}
				if err != nil {
					t.Fatalf("healthy candidate refused: %v", err)
				}
				var persisted Request
				if err := json.Unmarshal(metadata, &persisted); err != nil || persisted.Source != request.Source {
					t.Fatalf("healthy candidate not committed: %v %s", err, metadata)
				}
			})
		}
	}
}

// fixtureLocks are the native install locks rootCutoverFixture holds, by test.
var fixtureLocks = map[*testing.T]io.Closer{}

func unlockFixture(t *testing.T) error { return fixtureLocks[t].Close() }

func intentName(intent unixInstallIntent) string {
	if intent == unixPreparedUpdate {
		return "prepared"
	}
	return "supplied"
}

// rootCutoverFixture is an activated cutover's protected state in a temporary root: the candidate executable (this
// test binary, a real one for the platform) promoted, the previous one retained, the previous metadata, the native
// install state prepared and locked, and the install journal.
func rootCutoverFixture(t *testing.T) (installPaths, Request, installJournal) {
	t.Helper()
	root := t.TempDir()
	paths := installPaths{worker: filepath.Join(root, "pb"), workerRollback: filepath.Join(root, "rollback"), workerNext: filepath.Join(root, "next"), metadata: filepath.Join(root, "metadata"), journal: filepath.Join(root, "journal"), updateState: filepath.Join(root, "updates"), runtimeState: filepath.Join(root, "runtime")}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyFile(t, self, paths.worker)
	for path, body := range map[string]string{paths.workerRollback: "previous bytes", paths.metadata: "previous installation"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	length, sum, err := installsource.Digest(paths.worker)
	if err != nil {
		t.Fatal(err)
	}
	source := installsource.Source{Version: "dev-a", Platform: runtime.GOOS, Architecture: runtime.GOARCH, SHA256: sum, Length: length, Distribution: installsource.Custom}
	if err := os.Mkdir(paths.updateState, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := updated.LockUnixNativeInstall(context.Background(), paths.updateState)
	if err != nil {
		t.Fatal(err)
	}
	fixtureLocks[t] = lock
	t.Cleanup(func() { _ = lock.Close(); delete(fixtureLocks, t) })
	if err := updated.PrepareUnixNativeInstall(paths.updateState); err != nil {
		t.Fatal(err)
	}
	journal, err := newInstallJournal(paths, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJournal(paths.journal, journal); err != nil {
		t.Fatal(err)
	}
	request := Request{Schema: SchemaV1, Platform: runtime.GOOS, User: "root", Source: source, HelperListenAddress: "127.0.0.1:38080"}
	return paths, request, journal
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// The separate commit step (commit-supplied, Commit) records nothing while the new version's hostd is down.
func TestSeparateCommitRefusesStoppedCandidateHostd(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected install transaction requires root")
	}
	for _, candidate := range []struct {
		name  string
		hostd *fakeBaselineHostd
	}{{"hostd dies", &fakeBaselineHostd{registered: true}}, {"healthy", &fakeBaselineHostd{registered: true, running: true}}} {
		t.Run(candidate.name, func(t *testing.T) {
			paths, request, journal := rootCutoverFixture(t)
			journal.Stage = "services_started"
			if err := writeJournal(paths.journal, journal); err != nil {
				t.Fatal(err)
			}
			// The fixture holds the native lock; the separate commit takes it itself.
			if err := unlockFixture(t); err != nil {
				t.Fatal(err)
			}
			withFakeBaselineHostd(t, candidate.hostd)
			withShortCandidateGate(t, nil)
			err := commitPreparedInstallation(context.Background(), request, paths)
			metadata, readErr := os.ReadFile(paths.metadata)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !candidate.hostd.running {
				if !errors.Is(err, errCandidateHostdDown) || !bytes.Equal(metadata, []byte("previous installation")) {
					t.Fatalf("committed with the new hostd down: err=%v metadata=%s", err, metadata)
				}
				return
			}
			var persisted Request
			if err != nil || json.Unmarshal(metadata, &persisted) != nil || persisted.Source != request.Source {
				t.Fatalf("healthy candidate not committed: %v %s", err, metadata)
			}
		})
	}
}
