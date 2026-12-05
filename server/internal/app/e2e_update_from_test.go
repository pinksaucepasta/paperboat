package app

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
}

func candidateVersion(fault string) string { return "dev-e2e-cand-" + fault }

func (e *e2eCore) buildUpdateCandidates() error {
	for _, fault := range []string{"exit", "degraded", "late", "ok"} {
		if err := e.buildCandidate(fault); err != nil {
			return err
		}
		if err := e.copyCandidate(e.machines[0], fault); err != nil {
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
	if fault != "ok" {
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

// copyCandidate puts the built candidate at /home/pbt/pb-cand-<fault> in the machine.
func (e *e2eCore) copyCandidate(machine, fault string) error {
	dst := "/home/pbt/pb-cand-" + fault
	if _, err := e.run(time.Minute, "docker", "cp", filepath.Join(e.work, "pb-cand-"+fault), e.ctr(machine)+":"+dst); err != nil {
		return err
	}
	_, err := e.docker(machine, "bash", "-c", "chown pbt:pbt "+dst+" && chmod 755 "+dst) // `pb install` refuses a group-writable binary
	return err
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
