package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// updateFromRollback drives the real `pb update --from` on an enrolled systemd machine with four candidate builds:
// one whose hostd exits at once, one whose hostd keeps running but never serves, one that serves and dies 6 s
// later (all three made only with the test-only
// pbe2efault tag), and a healthy one. The broken ones must fail with ok:false, leave the version and the serving
// hostd generation as they were, and keep the machine reachable; the healthy one must commit. Regression: a
// candidate whose hostd died was committed ok:true because the old hostd answered /healthz during the handover.
func (e *e2eCore) updateFromRollback() {
	machine, peer := e.machines[0], e.machines[1]
	e.step("update --from: build candidates", e.buildUpdateCandidates)
	for _, fault := range []string{"exit", "degraded", "late"} {
		e.step("update --from: "+fault+" candidate rolls back", func() error { return e.updateFromBroken(machine, peer, fault) })
	}
	e.step("update --from: healthy candidate commits", func() error { return e.updateFromHealthy(machine, peer) })
	// Update matrix 12-05 S2/S5: a machine stopped with pb service stop (S2), also revoked (S5), updated and left stopped.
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
		if err := e.putCandidate(e.machines[0], fault); err != nil {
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

// hostdUnits lists the running hostd generation units, sorted, as systemd reports them.
func (e *e2eCore) hostdUnits(machine string) (string, error) {
	out, err := e.docker(machine, "systemctl", "list-units", "--no-legend", "--plain", "--state=running", "paperboat-hostd-*")
	if err != nil {
		return "", err
	}
	var units []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			units = append(units, f[0])
		}
	}
	if len(units) == 0 {
		return "", fmt.Errorf("no hostd unit running")
	}
	return strings.Join(units, ","), nil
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

// updateFrom runs pb update --from with a bound past the gate's (start wait + stable + answer wait, then rollback).
func (e *e2eCore) updateFrom(machine, file string) (map[string]any, error) {
	base := []string{"exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt", e.ctr(machine), ".local/bin/pb", "update", "--from", file, "--json"}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", base...)
	b, runErr := cmd.CombinedOutput() // the failure envelope may go to stderr
	out := string(b)
	line := lastLines(strings.TrimSpace(out), 1)
	var result map[string]any
	if err := json.Unmarshal([]byte(line), &result); err != nil {
		return nil, fmt.Errorf("pb update --from %s: no JSON result (%v): %q", file, runErr, lastBytes(out, 600))
	}
	return result, nil
}

func (e *e2eCore) updateFromBroken(machine, peer, fault string) error {
	before, err := e.pbVersion(machine)
	if err != nil {
		return err
	}
	units, err := e.hostdUnits(machine)
	if err != nil {
		return err
	}
	result, err := e.updateFrom(machine, "/home/pbt/pb-cand-"+fault)
	if err != nil {
		return err
	}
	if ok, _ := result["ok"].(bool); ok || result["ok"] == nil {
		return fmt.Errorf("broken candidate (%s) reported %v, want ok:false", fault, result)
	}
	failure, _ := result["error"].(map[string]any)
	reason, _ := failure["code"].(string)
	if reason == "" {
		return fmt.Errorf("broken candidate (%s): ok:false without a reason: %v", fault, result)
	}
	e.t.Logf("update --from %s candidate refused: %v", fault, result)
	return waitFor(30*time.Second, func() error {
		after, err := e.pbVersion(machine)
		if err != nil {
			return err
		}
		if after != before {
			return fmt.Errorf("version %q after a refused update, want %q", after, before)
		}
		now, err := e.hostdUnits(machine)
		if err != nil {
			return err
		}
		if now != units {
			return fmt.Errorf("hostd units %q after a refused update, want the old %q", now, units)
		}
		return e.pbWant("rollback-ok", peer, "exec", machine, "--", "echo", "rollback-ok")
	})
}

func (e *e2eCore) updateFromHealthy(machine, peer string) error {
	result, err := e.updateFrom(machine, "/home/pbt/pb-cand-ok")
	if err != nil {
		return err
	}
	if ok, present := result["ok"].(bool); present && !ok {
		return fmt.Errorf("healthy candidate refused: %v", result)
	}
	want := candidateVersion("ok")
	data, _ := result["data"].(map[string]any)
	if v, _ := data["version"].(string); v != want {
		return fmt.Errorf("healthy candidate result %v, want version %q", result, want)
	}
	return waitFor(30*time.Second, func() error {
		if v, err := e.pbVersion(machine); err != nil || v != want {
			return fmt.Errorf("version %q (%v), want %q", v, err, want)
		}
		return e.pbWant("update-ok", peer, "exec", machine, "--", "echo", "update-ok")
	})
}

// putCandidate copies a built candidate into a machine's home.
func (e *e2eCore) putCandidate(machine, fault string) error {
	dst := "/home/pbt/pb-cand-" + fault
	if _, err := e.run(time.Minute, "docker", "cp", filepath.Join(e.work, "pb-cand-"+fault), e.ctr(machine)+":"+dst); err != nil {
		return err
	}
	_, err := e.docker(machine, "bash", "-c", "chown pbt:pbt "+dst+" && chmod 755 "+dst) // `pb install` refuses a group-writable binary
	return err
}

// stoppedByOwner reports pb service status's stopped_by_owner: the machine was stopped with pb service stop.
func (e *e2eCore) stoppedByOwner(machine string) (bool, error) {
	out, err := e.pb(machine, "service", "status", "--json")
	if err != nil {
		return false, err
	}
	var v struct {
		Data struct {
			Stopped bool `json:"stopped_by_owner"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &v); err != nil {
		return false, fmt.Errorf("pb service status --json: %v: %q", err, lastBytes(out, 300))
	}
	return v.Data.Stopped, nil
}

// updateFromStopped (S2): a stopped machine updates, stays stopped on exactly one new hostd unit, a second identical
// update changes nothing, and pb service start brings the new version back online.
func (e *e2eCore) updateFromStopped(machine, peer string) error {
	if _, err := e.pbBound(2*time.Minute, machine, "service", "stop", "--json"); err != nil {
		return err
	}
	if err := e.updateStopped(machine); err != nil {
		return err
	}
	if _, err := e.pbBound(2*time.Minute, machine, "service", "start", "--json"); err != nil {
		return err
	}
	return waitFor(60*time.Second, func() error {
		if stopped, err := e.stoppedByOwner(machine); err != nil || stopped {
			return fmt.Errorf("still stopped after pb service start (%v)", err)
		}
		if v, err := e.pbVersion(machine); err != nil || v != candidateVersion("ok2") {
			return fmt.Errorf("version %q (%v), want %q", v, err, candidateVersion("ok2"))
		}
		return e.pbWant("started-ok", peer, "exec", machine, "--", "echo", "started-ok")
	})
}

// updateFromRevoked (S5): the same on a fresh machine (e2e-c, the spare enrollment token) that is stopped and then
// revoked by owner. A revoked machine is unreachable, so only the machine's own state is checked. The machine stays in
// e.machines for diagnose and cleanup until the step that removes it.
func (e *e2eCore) updateFromRevoked(owner string) error {
	const name = "e2e-c"
	e.machines = append(e.machines, name)
	if err := e.startMachine(name); err != nil {
		return err
	}
	if err := e.pair(name); err != nil {
		return err
	}
	if err := e.putCandidate(name, "ok2"); err != nil {
		return err
	}
	if _, err := e.pbBound(2*time.Minute, name, "service", "stop", "--json"); err != nil {
		return err
	}
	out, err := e.pb(owner, "machine", "revoke", name) // the preview prints the confirmation code
	if err != nil {
		out += err.Error()
	}
	code := regexp.MustCompile(`--confirm ([A-Za-z0-9]{6})`).FindStringSubmatch(out)
	if code == nil {
		return fmt.Errorf("pb machine revoke %s: no confirmation code: %s", name, lastBytes(out, 300))
	}
	if _, err := e.pb(owner, "machine", "revoke", name, "--confirm", code[1]); err != nil {
		return err
	}
	return e.updateStopped(name)
}

// updateStopped runs pb update --from twice on a stopped machine: the first moves it to the new candidate, the second
// is a no-op. Both report ok:true and the new version; the machine stays stopped on exactly one running hostd unit,
// a new one after the first update and the same one after the second.
func (e *e2eCore) updateStopped(machine string) error {
	want := candidateVersion("ok2")
	if stopped, err := e.stoppedByOwner(machine); err != nil || !stopped {
		return fmt.Errorf("not stopped before the update (%v)", err)
	}
	units, err := e.hostdUnits(machine)
	if err != nil {
		return err
	}
	for i, changed := range []bool{true, false} {
		result, err := e.updateFrom(machine, "/home/pbt/pb-cand-ok2")
		if err != nil {
			return err
		}
		data, _ := result["data"].(map[string]any)
		if ok, _ := result["ok"].(bool); !ok || data["version"] != want || data["changed"] != changed {
			return fmt.Errorf("update %d of a stopped machine: %v, want ok:true version %q changed %v", i+1, result, want, changed)
		}
		before := units
		if err := waitFor(30*time.Second, func() error {
			if v, err := e.pbVersion(machine); err != nil || v != want {
				return fmt.Errorf("version %q (%v), want %q", v, err, want)
			}
			if stopped, err := e.stoppedByOwner(machine); err != nil || !stopped {
				return fmt.Errorf("machine not stopped after update %d (%v)", i+1, err)
			}
			now, err := e.hostdUnits(machine)
			if err != nil {
				return err
			}
			if strings.Contains(now, ",") || (now == before) == changed {
				return fmt.Errorf("hostd units %q after update %d, want one unit, different from %q: %v", now, i+1, before, changed)
			}
			// The previous generation's unit file is removed by the update itself, so no reboot starts it again.
			files, err := e.docker(machine, "sh", "-c", "ls /etc/systemd/system/paperboat-hostd-u*-*.service")
			if err != nil {
				return err
			}
			if got := strings.Fields(files); len(got) != 1 || !strings.HasSuffix(got[0], "/"+now) {
				return fmt.Errorf("hostd unit files %q after update %d, want only %s", files, i+1, now)
			}
			units = now
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
