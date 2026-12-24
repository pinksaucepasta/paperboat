package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// updateFromRollback drives the real `sudo pb update --from` on an enrolled systemd machine with four candidate
// builds: one whose host child exits at once, one whose host child keeps running but never says ready, one that dies
// 6 s after it starts (all three made only with the test-only pbe2efault tag), and a healthy one. paperboatd installs
// each one and restarts onto it (rootupdate.install); a broken one must be rolled back by ConfirmOrRollback
// (`pb update status`: rolled_back), leaving the previous version installed, serving and the machine reachable; the
// healthy one must be confirmed (updated). Regression: a candidate whose host died was confirmed because the old host
// answered during the handover.
func (e *e2eCore) updateFromRollback() {
	machine, peer := e.machines[0], e.machines[1]
	e.step("update --from: build candidates", e.buildUpdateCandidates)
	for _, fault := range []string{"exit", "degraded", "late"} {
		e.step("update --from: "+fault+" candidate rolls back", func() error { return e.updateFromBroken(machine, peer, fault) })
	}
	e.step("update --from: healthy candidate commits", func() error { return e.updateFromHealthy(machine, peer) })
	// Update matrix 12-05 S2/S5: a machine taken offline with pb daemon stop (S2), also revoked (S5), updated and left offline.
	e.step("update --from: stopped machine updates and stays stopped", func() error { return e.updateFromStopped(machine, peer) })
	e.step("update --from: stopped and revoked machine updates", func() error { return e.updateFromRevoked(machine) })
	e.step("remove the revoked machine", func() error {
		_, err := e.run(time.Minute, "docker", "rm", "-f", e.ctr(e.machines[len(e.machines)-1]))
		e.machines = e.machines[:len(e.machines)-1]
		return err
	})
}

func candidateVersion(fault string) string { return "dev-e2e-cand-" + fault }

func (e *e2eCore) buildUpdateCandidates() error {
	for _, fault := range []string{"exit", "degraded", "late", "ok", "ok2"} {
		if err := e.buildCandidate(fault); err != nil {
			return err
		}
		if err := e.putBuild(e.machines[0], "pb-cand-"+fault); err != nil {
			return err
		}
	}
	return nil
}

// buildCandidate builds the candidate of one fault mode (or "ok") into the work directory.
func (e *e2eCore) buildCandidate(fault string) error {
	p := "github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	hook := "github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd.e2eHostdFaultMode"
	url := e.serverURL()
	flags := fmt.Sprintf("-X %[1]s.Version=%[2]s -X %[1]s.Commit=e2e -X %[1]s.ProtocolVersion=1 -X %[1]s.DefaultServerURL=%[3]s -X %[1]s.DefaultReleaseURL=%[3]s", p, candidateVersion(fault), url)
	args := []string{"build", "-trimpath"}
	if fault != "ok" && fault != "ok2" {
		flags += " -X " + hook + "=" + fault
		args = append(args, "-tags", "pbe2efault")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append(args, "-ldflags", flags, "-o", filepath.Join(e.work, "pb-cand-"+fault), "./cmd/pb")...)
	cmd.Dir, cmd.Env = filepath.Join(e.root, "cli"), append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build candidate %s: %w: %s", fault, err, lastBytes(string(b), 2000))
	}
	return nil
}

func (e *e2eCore) pbVersion(machine string) (string, error) {
	out, err := e.pb(machine, "version", "--json")
	if err != nil {
		return "", err
	}
	var v struct {
		Data struct{ Version string } `json:"data"`
	}
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &v); err != nil || v.Data.Version == "" {
		return "", fmt.Errorf("pb version --json: no version (%v): %q", err, lastBytes(out, 300))
	}
	return v.Data.Version, nil
}

// buildDir holds the builds `pb update --from` installs: paperboatd takes a supplied file only from folders held by
// root, owned by root (rootupdate openSupplied), as an administrator would place a downloaded build.
const buildDir = "/opt/pbe2e"

func buildPath(name string) string { return buildDir + "/" + name }

// putBuild copies a build from the work directory into buildDir, root-owned and not writable by others (`pb install`
// refuses a group-writable binary, `pb update --from` one not owned by root).
func (e *e2eCore) putBuild(machine, name string) error {
	if _, err := e.docker(machine, "install", "-d", "-o", "root", "-g", "root", "-m", "755", buildDir); err != nil {
		return err
	}
	if _, err := e.run(time.Minute, "docker", "cp", filepath.Join(e.work, name), e.ctr(machine)+":"+buildPath(name)); err != nil {
		return err
	}
	_, err := e.docker(machine, "bash", "-c", "chown root:root "+buildPath(name)+" && chmod 755 "+buildPath(name))
	return err
}

// updateFrom runs `sudo pb update --from <file> --json` as the machine's user, as an administrator does (the
// operation is paperboatd's administrator-only update-from). It returns the JSON result and the whole output: a
// refusal's JSON envelope may go to stderr.
func (e *e2eCore) updateFrom(machine, file string) (map[string]any, string, error) {
	base := []string{"exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt", e.ctr(machine),
		"sudo", "-n", "/usr/local/bin/pb", "update", "--from", file, "--json"}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	b, runErr := exec.CommandContext(ctx, "docker", base...).CombinedOutput()
	out := string(b)
	var result map[string]any
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &result); err != nil {
		return nil, out, fmt.Errorf("pb update --from %s: no JSON result (%v): %q", file, runErr, lastBytes(out, 600))
	}
	return result, out, nil
}

// installed checks update-from's answer: paperboatd verified and installed the build, and pb stayed until the restart
// confirmed it (rootupdate.ConfirmOrRollback).
func installed(result map[string]any, want string) error {
	data, _ := result["data"].(map[string]any)
	if ok, _ := result["ok"].(bool); !ok || data["result"] != "updated" || data["to"] != want {
		return fmt.Errorf("pb update --from answered %v, want ok:true result updated to %q", result, want)
	}
	return nil
}

// wentBack checks the answer for a broken build: pb stayed through the rollback and says the version did not change.
func wentBack(result map[string]any) error {
	failure, _ := result["error"].(map[string]any)
	if ok, _ := result["ok"].(bool); ok || failure["code"] != "update_rolled_back" || failure["state_changed"] != false {
		return fmt.Errorf("pb update --from answered %v, want ok:false code update_rolled_back, state unchanged", result)
	}
	return nil
}

// notNewer checks the refusal of a build that already runs: ok:false, nothing installed (rootupdate verifySupplied).
func notNewer(result map[string]any, out string) error {
	if ok, _ := result["ok"].(bool); ok || !strings.Contains(out, "not newer") {
		return fmt.Errorf("the same build again answered %q, want the not-newer refusal", lastBytes(out, 600))
	}
	return nil
}

// updateState is the part of `pb update status --json` the update checks read.
type updateState struct {
	LastResult        string    `json:"last_result"`
	LastTo            string    `json:"last_to"`
	ActivationPending bool      `json:"activation_pending"`
	LastCheck         time.Time `json:"last_check"`
	NextCheck         time.Time `json:"next_check"`
	LastFailure       string    `json:"last_failure"`
	ActivationFailure string    `json:"activation_failure"` // a rollback's reason, so a failed confirm names its cause
}

func (e *e2eCore) updateStatus(machine string) (updateState, error) {
	out, err := e.pb(machine, "update", "status", "--json")
	if err != nil {
		return updateState{}, fmt.Errorf("pb update status: %w", err)
	}
	var envelope struct {
		Data *updateState `json:"data"`
	}
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &envelope); err != nil || envelope.Data == nil {
		return updateState{}, fmt.Errorf("pb update status: %v: %s", err, lastBytes(out, 400))
	}
	return *envelope.Data, nil
}

// lastUpdate waits until `pb update status` reports the outcome of the update to want.
func (e *e2eCore) lastUpdate(machine, result, want string) error {
	st, err := e.updateStatus(machine)
	if err != nil {
		return err
	}
	if st.LastResult != result || st.LastTo != want || st.ActivationPending {
		return fmt.Errorf("last update %s to %s (pending %v), want %s to %s", st.LastResult, st.LastTo, st.ActivationPending, result, want)
	}
	return nil
}

// serviceState is `pb daemon status --json`: paperboatd's own answer.
type serviceState struct {
	Version     string `json:"version"`
	HostRunning bool   `json:"host_running"`
	HostReady   bool   `json:"host_ready"`
	Stopped     bool   `json:"stopped_by_owner"`
}

func (e *e2eCore) serviceStatus(machine string) (serviceState, error) {
	out, err := e.pb(machine, "daemon", "status", "--json")
	if err != nil {
		return serviceState{}, err
	}
	var v struct {
		Data *serviceState `json:"data"`
	}
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &v); err != nil || v.Data == nil {
		return serviceState{}, fmt.Errorf("pb daemon status --json: %v: %q", err, lastBytes(out, 300))
	}
	return *v.Data, nil
}

// stoppedByOwner reports pb daemon status's stopped_by_owner: the machine was taken offline with pb daemon stop.
func (e *e2eCore) stoppedByOwner(machine string) (bool, error) {
	st, err := e.serviceStatus(machine)
	return st.Stopped, err
}

// serving: paperboatd runs version and its host child is ready.
func (e *e2eCore) serving(machine, version string) error {
	st, err := e.serviceStatus(machine)
	if err != nil {
		return err
	}
	if st.Version != version || !st.HostReady {
		return fmt.Errorf("paperboatd %+v, want version %s with its host ready", st, version)
	}
	return nil
}

// updateRolledBackWait bounds a broken candidate's rollback: paperboatd's restart, the ready limit
// (rootupdate defaultReadyLimit, 90 s), the restore and the restart onto the previous version.
const updateRolledBackWait = 4 * time.Minute

func (e *e2eCore) updateFromBroken(machine, peer, fault string) error {
	before, err := e.pbVersion(machine)
	if err != nil {
		return err
	}
	result, _, err := e.updateFrom(machine, buildPath("pb-cand-"+fault))
	if err != nil {
		return err
	}
	if err := wentBack(result); err != nil {
		return err
	}
	return waitFor(updateRolledBackWait, func() error {
		if err := e.lastUpdate(machine, "rolled_back", candidateVersion(fault)); err != nil {
			return err
		}
		if after, err := e.pbVersion(machine); err != nil || after != before {
			return fmt.Errorf("version %q (%v) after a rolled back update, want %q", after, err, before)
		}
		if err := e.serving(machine, before); err != nil {
			return err
		}
		return e.pbWant("rollback-ok", peer, "exec", machine, "--", "echo", "rollback-ok")
	})
}

func (e *e2eCore) updateFromHealthy(machine, peer string) error {
	want := candidateVersion("ok")
	result, _, err := e.updateFrom(machine, buildPath("pb-cand-ok"))
	if err != nil {
		return err
	}
	if err := installed(result, want); err != nil {
		return err
	}
	// Confirmed once the host child said ready and stayed ready for the stability window (one minute).
	return waitFor(updateRolledBackWait, func() error {
		if err := e.lastUpdate(machine, "updated", want); err != nil {
			return err
		}
		if v, err := e.pbVersion(machine); err != nil || v != want {
			return fmt.Errorf("version %q (%v), want %q", v, err, want)
		}
		if err := e.serving(machine, want); err != nil {
			return err
		}
		return e.pbWant("update-ok", peer, "exec", machine, "--", "echo", "update-ok")
	})
}

// updateFromStopped (S2): a machine taken offline updates and stays offline, the same build again changes nothing,
// and pb daemon start brings the new version back online.
func (e *e2eCore) updateFromStopped(machine, peer string) error {
	if _, err := e.pbBound(2*time.Minute, machine, "daemon", "stop", "--json"); err != nil {
		return err
	}
	if err := e.updateStopped(machine); err != nil {
		return err
	}
	if _, err := e.pbBound(2*time.Minute, machine, "daemon", "start", "--json"); err != nil {
		return err
	}
	return waitFor(60*time.Second, func() error {
		if stopped, err := e.stoppedByOwner(machine); err != nil || stopped {
			return fmt.Errorf("still stopped after pb daemon start (%v)", err)
		}
		if v, err := e.pbVersion(machine); err != nil || v != candidateVersion("ok2") {
			return fmt.Errorf("version %q (%v), want %q", v, err, candidateVersion("ok2"))
		}
		return e.pbWant("started-ok", peer, "exec", machine, "--", "echo", "started-ok")
	})
}

// updateFromRevoked (S5): the same on a fresh machine (e2e-c, an enrollment token minted when the step starts) that is taken offline and
// then revoked by owner. A revoked machine is unreachable, so only the machine's own state is checked. The machine
// stays in e.machines for diagnose and cleanup until the step that removes it.
func (e *e2eCore) updateFromRevoked(owner string) error {
	const name = "e2e-c"
	e.machines = append(e.machines, name)
	if err := e.startMachine(name); err != nil {
		return err
	}
	// Minted now, not at seed time: the seed token's 10 min lifetime ran out when earlier steps were slow.
	token, err := e.mintToken(&mxAuth{session: e2eSession, csrf: e2eCSRF})
	if err != nil {
		return err
	}
	if err := e.pairWith(name, token); err != nil {
		return err
	}
	if err := e.putBuild(name, "pb-cand-ok2"); err != nil {
		return err
	}
	if _, err := e.pbBound(2*time.Minute, name, "daemon", "stop", "--json"); err != nil {
		return err
	}
	if _, err := e.pb(owner, "machine", "revoke", name, "--yes"); err != nil {
		return err
	}
	return e.updateStopped(name)
}

// daemonPID is paperboatd.service's main process: an update restarts paperboatd in place (same PID), so only a
// restart by systemd changes it.
func (e *e2eCore) daemonPID(machine string) (string, error) {
	out, err := e.docker(machine, "systemctl", "show", "-p", "MainPID", "--value", "paperboatd")
	if pid := strings.TrimSpace(out); err != nil || pid == "" || pid == "0" {
		return "", fmt.Errorf("paperboatd has no main process (%v): %q", err, out)
	}
	return strings.TrimSpace(out), nil
}

// updateStopped runs pb update --from twice on a machine taken offline: the first installs the new candidate, which
// paperboatd confirms while offline (no host child is started); the second, the same build, is refused as not newer
// and changes nothing. The machine stays offline throughout and paperboatd.service stays the one unit.
func (e *e2eCore) updateStopped(machine string) error {
	want := candidateVersion("ok2")
	if stopped, err := e.stoppedByOwner(machine); err != nil || !stopped {
		return fmt.Errorf("not stopped before the update (%v)", err)
	}
	result, _, err := e.updateFrom(machine, buildPath("pb-cand-ok2"))
	if err != nil {
		return err
	}
	if err := installed(result, want); err != nil {
		return err
	}
	offline := func() error {
		if v, err := e.pbVersion(machine); err != nil || v != want {
			return fmt.Errorf("version %q (%v), want %q", v, err, want)
		}
		st, err := e.serviceStatus(machine)
		if err != nil || !st.Stopped || st.HostRunning {
			return fmt.Errorf("the machine is not offline after the update: %+v (%v)", st, err)
		}
		// One service: no other Paperboat unit exists for a reboot to start.
		units, err := e.docker(machine, "bash", "-c", "systemctl list-unit-files --plain --no-legend --no-pager 'paperboat*' | awk '{print $1}'")
		if err != nil || strings.TrimSpace(units) != "paperboatd.service" {
			return fmt.Errorf("Paperboat unit files %q (%v), want only paperboatd.service", units, err)
		}
		return nil
	}
	var pid string
	if err := waitFor(updateRolledBackWait, func() (err error) {
		if err := e.lastUpdate(machine, "updated", want); err != nil {
			return err
		}
		if err := offline(); err != nil {
			return err
		}
		pid, err = e.daemonPID(machine)
		return err
	}); err != nil {
		return err
	}
	result, out, err := e.updateFrom(machine, buildPath("pb-cand-ok2"))
	if err != nil {
		return err
	}
	if err := notNewer(result, out); err != nil {
		return err
	}
	if err := offline(); err != nil {
		return err
	}
	if now, err := e.daemonPID(machine); err != nil || now != pid {
		return fmt.Errorf("paperboatd restarted (%s -> %s, %v) for a refused update", pid, now, err)
	}
	return nil
}
