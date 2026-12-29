package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// The upgrade matrix of TestE2ECore (runbook update-matrix-20261205: states S2-S12; S1 is updateFromHealthy and
// the `pb install of HEAD` skew step). Each state is set up on a machine running the HEAD build (FROM), then the
// candidate "ok" build (TO) is installed over it, once through each path:
//
//	P1  `pb install` of the TO binary over the existing install (the release's clients step)
//	P2  `pb update --from <TO binary>`
//	P3  `pb update --force`: paperboatd's updater (rootupdate) resolves this run's signed TUF channel, downloads TO from the
//	    stand-in release host and activates it (e2e_update_p3_test.go; FROM and TO are official e2etest builds there)
//
// P3 runs for the states where an automatic update applies (S1 healthy, S2-S5, S7, S8, S10, S11).
//
// Every case runs on its own container and checks the spec's pass criteria: the upgrade succeeds, the version is TO,
// the state is the one it was in (stopped stays stopped, signed out stays signed out, revoked stays revoked), nothing
// of FROM is left (processes by binary hash), and a second identical upgrade changes nothing (no restart of paperboatd's
// host child; `pb update --from` refuses a build that already runs as not newer).
// A failing case fails only its own subtest, so one run reports every failure.

// e2eMatrixAccount is the seeded account the matrix's machines belong to (e2e_postgres_test.go); its session and
// CSRF token are fixtures of a throwaway database.
const (
	e2eMatrixAccount                = "usr_e2e3"
	e2eMatrixSession, e2eMatrixCSRF = "e2e-session-3", "e2e-csrf-3"
	matrixParallel                  = 4
)

// matrixKnownFailures are the cells that fail on main today; each skips with the tracking line until its fix
// lands (the fix removes the entry).
var matrixKnownFailures = func() map[string]bool {
	known := map[string]bool{}
	return known
}()

const matrixTracking = "update-matrix 12-05: fails on main, fix in progress"

// mxAuth is the matrix account's console session, shared by every case.
type mxAuth struct {
	mu            sync.Mutex
	session, csrf string
}

type mxState struct {
	id, name string
	paths    []string // P1/P2 when empty
	setup    func(m *mx) error
	// upgrade replaces the plain single upgrade for states that are about the upgrade itself.
	upgrade func(m *mx) error
	// after checks what the state promises beyond "unchanged".
	after func(m *mx, before, after mxSnap) error
	// follow is the action the state's user takes next (start, sign in, pair again); nil: the machine is reachable.
	follow func(m *mx) error
	// joins: the state is about pairing a computer that belongs nowhere, which is its upgrade (joinByPairing).
	joins bool
	// noAutomatic: the automatic updater (P3) leaves this state as it is (user decision 2026-12-07: it acts only on a
	// running, signed-in machine); `pb install` and `pb update --from` (P1/P2) still update it.
	noAutomatic bool
}

// mx is one cell: a machine in one state and one path.
// mxFails collects each failed cell's first error line, for one table at the end (a parallel run's log interleaves).
type mxFails struct {
	mu    sync.Mutex
	lines []string
}

func (f *mxFails) add(key, line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, "MATRIX FAIL "+key+" "+line)
}

// mxIDs are the server ids of every machine a cell created (a re-pair makes a second one), shared by the cell's
// subtests so that cleanup frees them all.
type mxIDs struct {
	mu  sync.Mutex
	ids []string
}

func (i *mxIDs) add(id string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.ids = append(i.ids, id)
}

func (i *mxIDs) has(id string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Contains(i.ids, id)
}

type mx struct {
	*e2eCore
	created    *mxIDs
	key        string // "S2/P1": the cell
	fails      *mxFails
	name, path string // machine name, "P1" or "P2"
	st         mxState
	id         string // the machine's id on the server ("" until paired)
	fromSHA    string
	toSHA      string
	toFile     string // what P1/P2 install ("" for P3)
	want       string // TO's version
}

type mxSnap struct {
	Version      string
	Stopped      string // pb daemon status: stopped_by_owner ("n/a" when the status cannot be read)
	DaemonEnable string
	DaemonPID    string
	Host         string // paperboatd's host child (pb daemon __host): its pid, "" when none runs
	Registered   bool
	Auth         string
	Server       string // status and state as the server answers for the machine
}

func (e *e2eCore) updateMatrix() {
	e.matrixAuth = &mxAuth{session: e2eMatrixSession, csrf: e2eMatrixCSRF}
	fromSHA, toSHA := fileSHA(e.t, filepath.Join(e.work, "pb")), fileSHA(e.t, filepath.Join(e.work, "pb-cand-ok"))
	p3Err := e.p3Setup() // a failure fails the P3 cells only
	if p3Err != nil {
		e.t.Logf("P3 channel setup failed: %v", p3Err)
	}
	all := []string{"P1", "P2", "P3"}
	states := []mxState{
		{id: "S1", name: "healthy", setup: (*mx).pairRunning, paths: []string{"P3"}},
		{id: "S2", name: "stopped", setup: (*mx).pairStopped, follow: (*mx).startWorks, paths: all, noAutomatic: true},
		{id: "S3", name: "signed_out", setup: (*mx).pairSignedOut, follow: (*mx).loginWorks, paths: all, noAutomatic: true},
		{id: "S4", name: "revoked", setup: (*mx).pairRevoked, after: (*mx).stillRevoked, follow: (*mx).loginAgain, paths: all, noAutomatic: true},
		{id: "S5", name: "revoked_stopped", setup: (*mx).pairRevokedStopped, after: (*mx).stillRevoked, follow: (*mx).loginAgain, paths: all, noAutomatic: true},
		{id: "S6", name: "never_paired", setup: (*mx).installOnly, follow: (*mx).pairAgain},
		{id: "S6j", name: "joins_at_server_version", setup: (*mx).installOnly, joins: true, paths: []string{"P3"}},
		{id: "S7", name: "host_killed", setup: (*mx).pairHostKilled, paths: all},
		{id: "S8", name: "interrupted", setup: (*mx).pairRunning, upgrade: (*mx).upgradeInterrupted, paths: all},
		{id: "S9", name: "two_at_once", setup: (*mx).pairRunning, upgrade: (*mx).upgradeTwoAtOnce},
		{id: "S10", name: "service_disabled", setup: (*mx).pairDisabled, paths: all, noAutomatic: true},
		{id: "S11", name: "offline", setup: (*mx).pairRunning, upgrade: (*mx).upgradeOffline, after: (*mx).backOnline, paths: all},
		{id: "S11n", name: "network_down", setup: (*mx).pairRunning, upgrade: (*mx).upgradeNetworkDown, after: (*mx).backOnline},
		{id: "S12", name: "downgrade_then_upgrade", setup: (*mx).pairRunning, upgrade: (*mx).upgradeAfterDowngrade},
	}
	fails := &mxFails{}
	e.t.Run("update-matrix", func(t *testing.T) {
		slots := make(chan struct{}, matrixParallel)

		for _, st := range states {
			paths := st.paths
			if paths == nil {
				paths = []string{"P1", "P2"}
			}
			for _, path := range paths {
				t.Run(st.id+"_"+st.name+"_"+path, func(t *testing.T) {
					t.Parallel()
					if matrixKnownFailures[st.id+"/"+path] {
						t.Skip(matrixTracking)
					}
					slots <- struct{}{}
					defer func() { <-slots }()
					sub := *e
					sub.t = t
					m := &mx{e2eCore: &sub, name: "e2e-" + strings.ToLower(st.id) + "-" + strings.ToLower(path), path: path, st: st, key: st.id + "/" + path, fails: fails, created: &mxIDs{},
						fromSHA: fromSHA, toSHA: toSHA, toFile: buildPath("pb-cand-ok"), want: candidateVersion("ok")}
					if path == "P3" {
						if p3Err != nil {
							fails.add(m.key, "P3 channel setup: "+p3Err.Error())
							t.Fatalf("P3 channel setup: %v", p3Err)
						}
						m.fromSHA, m.toSHA, m.toFile, m.want = fileSHA(t, e.p3.fromPath), fileSHA(t, e.p3.toPath), "", e.p3.to
					}
					m.execute()
				})
			}
		}
	})
	sort.Strings(fails.lines) // the subtests have all ended here
	for _, line := range fails.lines {
		e.t.Log(line)
	}
}

func fileSHA(t *testing.T, path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (m *mx) execute() {
	m.t.Cleanup(m.cleanup)
	m.mstep("start machine", func() error {
		if err := m.startMachine(m.name); err != nil {
			return err
		}
		if m.path == "P3" { // FROM is the official e2etest build; TO comes from the channel
			if _, err := m.run(time.Minute, "docker", "cp", m.p3.fromPath, m.ctr(m.name)+":/home/pbt/pb"); err != nil {
				return err
			}
			_, err := m.docker(m.name, "bash", "-c", "chown pbt:pbt /home/pbt/pb && chmod 755 /home/pbt/pb")
			return err
		}
		return m.putBuild(m.name, "pb-cand-ok")
	})
	m.mstep("set up "+m.st.id+" "+m.st.name, func() error { return m.st.setup(m) })
	if m.st.joins { // there is no state before to preserve
		m.mstep("pb pair takes the server's version, then joins", m.joinByPairing)
		m.mstep("no process of the old version is left", func() error { return m.noLeftovers(m.fromSHA) })
		m.child("doctor", "doctor", func(c *mx) { c.mstep("pb doctor shows no setup failure", c.doctor) })
		return
	}
	var before mxSnap
	m.mstep("state before the upgrade", func() (err error) {
		before, err = m.snapshot()
		m.t.Logf("before: %+v", before)
		return err
	})
	if m.path == "P3" && m.st.noAutomatic {
		m.mstep("the automatic updater leaves the machine as it is", func() error { return m.noAutomaticUpdate(before) })
		m.child("doctor", "doctor", func(c *mx) { c.mstep("pb doctor shows no setup failure", c.doctor) })
		m.child("follow_up", "follow", func(c *mx) { c.mstep("the state's next action works", c.followUp) })
		return
	}
	m.mstep(m.path+" upgrade", func() error { return m.upgrade() })
	m.mstep("the new version is active and the state is preserved", func() error {
		return waitFor(60*time.Second, func() error {
			after, err := m.snapshot()
			if err != nil {
				return err
			}
			return m.verify(before, after)
		})
	})
	m.mstep("no process of the old version is left", func() error { return m.noLeftovers(m.fromSHA) })
	m.child("second_upgrade_noop", "noop", func(c *mx) { c.noop(before) })
	m.child("doctor", "doctor", func(c *mx) { c.mstep("pb doctor shows no setup failure", c.doctor) })
	m.child("follow_up", "follow", func(c *mx) { c.mstep("the state's next action works", c.followUp) }) // last: it changes the state
}

// child runs one check as its own subtest of the cell, so a known failure skips only it.
func (m *mx) child(name, key string, fn func(c *mx)) {
	m.t.Run(name, func(t *testing.T) {
		if matrixKnownFailures[m.key+"/"+key] {
			t.Skip(matrixTracking)
		}
		core := *m.e2eCore
		core.t = t
		c := *m
		c.e2eCore, c.key = &core, m.key+"/"+key
		fn(&c)
	})
}

// noop: a second identical upgrade must leave the machine as it is, from a settled baseline. pb install says it
// skipped the install; pb update --from refuses the build that already runs as not newer (rootupdate verifySupplied).
func (m *mx) noop(before mxSnap) {
	m.mstep("a second identical upgrade is a no-op", func() error {
		if err := m.confirmed(); err != nil {
			return err
		}
		// After the leftovers are gone and paperboatd runs again (an activation that restarts the unit leaves MainPID 0
		// for RestartSec): the baseline the second upgrade must leave alone.
		var settled mxSnap
		if err := waitFor(60*time.Second, func() (err error) { settled, err = m.snapshot(); return err }); err != nil {
			return err
		}
		proc, cancel := m.startUpgrade(m.toFile)
		defer cancel()
		err := m.finishUpgrade(proc, m.toFile)
		switch out := proc.out.String(); {
		case m.path == "P2" && (err == nil || !strings.Contains(out, "not newer")):
			return fmt.Errorf("the second pb update --from was not refused as not newer (%v): %s", err, lastBytes(out, 600))
		case m.path != "P2" && err != nil:
			return err
		case m.path == "P1" && !strings.Contains(out, "nothing changed"):
			return fmt.Errorf("the second pb install did not report the build as already installed: %s", lastBytes(out, 600))
		}
		return waitFor(30*time.Second, func() error {
			again, err := m.snapshot()
			if err != nil {
				return err
			}
			if err := m.verify(settled, again); err != nil { // settled: an after hook (S2 starts the stopped service) ran since before
				return err
			}
			if again.Host != settled.Host || again.DaemonPID != settled.DaemonPID {
				return fmt.Errorf("the second upgrade changed the machine:\n first: %+v\nsecond: %+v", settled, again)
			}
			return nil
		})
	})
}

func (m *mx) mstep(name string, fn func() error) {
	m.t.Helper()
	started := time.Now()
	if err := fn(); err != nil {
		m.fails.add(m.key, fmt.Sprintf("step %q: %s", name, strings.SplitN(err.Error(), "\n", 2)[0]))
		m.diag()
		m.t.Fatalf("%s %s step %q failed after %s: %v", m.st.id, m.path, name, time.Since(started).Round(time.Millisecond), err)
	}
	m.t.Logf("step %q ok (%s)", name, time.Since(started).Round(time.Millisecond))
}

func (m *mx) diag() {
	out, _ := m.docker(m.name, "journalctl", "--no-pager", "-n", "60", "-u", "paperboat*")
	m.t.Logf("--- %s system journal (paperboat units)\n%s", m.name, out)
	snap, err := m.snapshot()
	m.t.Logf("--- %s now: %+v (%v)", m.name, snap, err)
}

// verify is the pass criteria that hold once the upgrade returned: TO is the version and the state is as before.
func (m *mx) verify(before, after mxSnap) error {
	if after.Version != m.want {
		return fmt.Errorf("version %q, want %q", after.Version, m.want)
	}
	for name, pair := range map[string][2]any{"stopped by the owner": {before.Stopped, after.Stopped}, "daemon service enablement": {before.DaemonEnable, after.DaemonEnable},
		"sign-in": {before.Auth, after.Auth}, "server's view": {before.Server, after.Server}} {
		if pair[0] != pair[1] {
			return fmt.Errorf("%s changed: %v -> %v", name, pair[0], pair[1])
		}
	}
	if before.Registered != after.Registered && !strings.HasPrefix(before.Server, "410") && before.Server != "" {
		return fmt.Errorf("paired changed: %v -> %v", before.Registered, after.Registered)
	}
	if m.st.after != nil {
		return m.st.after(m, before, after)
	}
	return nil
}

// snapshot reads everything a case compares, each command bounded by docker()'s and pb()'s 45 s.
func (m *mx) snapshot() (s mxSnap, err error) {
	if s.Version, err = m.pbVersion(m.name); err != nil {
		return s, err
	}
	daemon := func(args ...string) string {
		out, _ := m.docker(m.name, append([]string{"systemctl"}, args...)...)
		return strings.TrimSpace(out)
	}
	s.DaemonEnable = daemon("is-enabled", "paperboatd")
	if s.DaemonEnable == "" { // is-enabled prints its state even when it exits non-zero
		return s, fmt.Errorf("systemctl answered nothing for paperboatd")
	}
	s.Stopped = "n/a"
	if stopped, err := m.stoppedByOwner(m.name); err == nil {
		s.Stopped = fmt.Sprint(stopped)
	}
	s.DaemonPID = daemon("show", "-p", "MainPID", "--value", "paperboatd")
	if s.Host, err = m.hostChild(m.name); err != nil {
		return s, err
	}
	_, regErr := m.docker(m.name, "test", "-f", "/home/pbt/.local/state/paperboat/runtime/machine-registration.json")
	s.Registered = regErr == nil
	authOut, authErr := m.pb(m.name, "auth", "status")
	s.Auth = fmt.Sprintf("ok=%t %s", authErr == nil, strings.TrimSpace(strings.SplitN(authOut+"\n", "\n", 2)[0])) // not the expiry line
	if m.id != "" {
		status, data, err := m.api(http.MethodGet, "/v1/machines/"+url.PathEscape(m.id), "")
		if err != nil {
			return s, err
		}
		state, _ := data["state"].(string)
		s.Server = fmt.Sprintf("%d %s", status, state)
	}
	return s, nil
}

// noLeftoversWait bounds noLeftovers: paperboatd restarts in place 1 s after it answers the update (rootupdate
// restartDelay) and FROM's host child ends when its pipe closes at that exec; loaded CI runners are slow.
const noLeftoversWait = 2 * time.Minute

// noLeftovers waits (bounded) until no process runs the given binary. The sessions child (pb daemon __sessions) is no
// leftover: an update never stops it, so terminals survive (paperboatd_unix.go StartSessions, rootupdate package doc).
func (m *mx) noLeftovers(sha string) error {
	script := `for d in /proc/[0-9]*; do s=$(sha256sum $d/exe 2>/dev/null | cut -d' ' -f1); [ "$s" = ` + sha + ` ] && ! tr '\0' ' ' < $d/cmdline | grep -q ' daemon __sessions' && echo "$(basename $d) $(tr '\0' ' ' < $d/cmdline)"; done; true`
	return waitFor(noLeftoversWait, func() error {
		out, err := m.docker(m.name, "bash", "-c", script)
		if err != nil {
			return err
		}
		if left := strings.TrimSpace(out); left != "" {
			return fmt.Errorf("processes of the old build still run:\n%s", left)
		}
		return nil
	})
}

// upgrade is the case's one upgrade (the state's own, or the plain path).
func (m *mx) upgrade() error {
	if m.st.upgrade != nil {
		return m.st.upgrade(m)
	}
	if m.path == "P3" {
		return m.automaticUpgrade()
	}
	return m.upgradeWith(m.toFile)
}

// upgradeCommand is the path's command as the machine's user (P2 through sudo, as an administrator runs it): argv of
// the one upgrade to file.
func (m *mx) upgradeCommand(file string) []string {
	switch m.path {
	case "P1":
		return []string{file, "--server", m.serverURL(), "install"}
	case "P3": // --force: install the verified download without the interactive approval
		return []string{"/usr/local/bin/pb", "update", "--force", "--json"}
	}
	return []string{"sudo", "-n", "/usr/local/bin/pb", "update", "--from", file, "--json"}
}

// upgradeWith runs the path to file and waits for it (6 min, past the gate's own bounds).
func (m *mx) upgradeWith(file string) error {
	cmd, cancel := m.startUpgrade(file)
	defer cancel()
	return m.finishUpgrade(cmd, file)
}

func (m *mx) startUpgrade(file string) (*mxProc, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	base := []string{"exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt", m.ctr(m.name)}
	cmd := exec.CommandContext(ctx, "docker", append(base, m.upgradeCommand(file)...)...)
	p := &mxProc{cmd: cmd}
	cmd.Stdout, cmd.Stderr = &p.out, &p.out
	p.err = cmd.Start()
	return p, cancel
}

type mxProc struct {
	cmd *exec.Cmd
	out bytes.Buffer
	err error
}

func (m *mx) finishUpgrade(p *mxProc, file string) error {
	if p.err != nil {
		return p.err
	}
	runErr := p.cmd.Wait()
	out := p.out.String()
	if m.path == "P1" {
		if runErr != nil {
			return fmt.Errorf("pb install of %s: %w: %s", file, runErr, lastBytes(out, 1200))
		}
		return nil
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &result); err != nil {
		return fmt.Errorf("%s: no JSON result (%v): %q", strings.Join(m.upgradeCommand(file), " "), runErr, lastBytes(out, 1200))
	}
	if ok, present := result["ok"].(bool); (present && !ok) || runErr != nil {
		return fmt.Errorf("%s refused: %v", strings.Join(m.upgradeCommand(file), " "), lastBytes(out, 1200))
	}
	return nil
}

// --- state setups ---

func (m *mx) pairRunning() error {
	token, err := m.mintToken()
	if err != nil {
		return err
	}
	if err := m.pairWith(m.name, token); err != nil {
		return err
	}
	return m.adopt()
}

func (m *mx) installOnly() error {
	if err := m.installPB(m.name); err != nil {
		return err
	}
	if _, err := m.docker(m.name, "test", "!", "-f", "/home/pbt/.local/state/paperboat/runtime/machine-registration.json"); err != nil {
		return fmt.Errorf("an install alone paired the machine: %w", err)
	}
	return nil
}

func (m *mx) userService(action string) error {
	if out, err := m.pbBound(2*time.Minute, m.name, "daemon", action, "--json"); err != nil { // pb daemon stop / start: the owner's stop
		return fmt.Errorf("pb daemon %s: %w: %s", action, err, lastBytes(out, 300))
	}
	return waitFor(30*time.Second, func() error {
		stopped, err := m.stoppedByOwner(m.name)
		if err != nil || stopped != (action == "stop") {
			return fmt.Errorf("stopped_by_owner is %v (%v) after pb daemon %s", stopped, err, action)
		}
		return nil
	})
}

func (m *mx) pairStopped() error {
	if err := m.pairRunning(); err != nil {
		return err
	}
	return m.userService("stop")
}

func (m *mx) pairSignedOut() error {
	if err := m.pairRunning(); err != nil {
		return err
	}
	if out, err := m.pb(m.name, "logout"); err != nil {
		return fmt.Errorf("pb logout: %w: %s", err, lastBytes(out, 300))
	}
	if out, _ := m.pb(m.name, "auth", "status"); !strings.Contains(out, "Not signed in") {
		return fmt.Errorf("still signed in after pb logout: %s", lastBytes(out, 300))
	}
	return nil
}

func (m *mx) pairRevoked() error {
	if err := m.pairRunning(); err != nil {
		return err
	}
	return m.revoke()
}

func (m *mx) revoke() error {
	if status, _, err := m.api(http.MethodPost, "/v1/machines/"+url.PathEscape(m.id)+"/disconnect", ""); err != nil || status >= 300 {
		return fmt.Errorf("revoke %s: status %d: %v", m.id, status, err)
	}
	return nil
}

func (m *mx) pairRevokedStopped() error { // stopped first: a revoked machine's service status is unreadable
	if err := m.pairStopped(); err != nil {
		return err
	}
	return m.revoke()
}

// stillRevoked: the server must not have brought the machine back.
func (m *mx) stillRevoked(before, after mxSnap) error {
	if strings.HasPrefix(after.Server, "200 ") {
		return fmt.Errorf("the revoked machine is active on the server again: %s", after.Server)
	}
	return nil
}

// hostChild is the pid of paperboatd's host child (pb daemon __host), "" when none runs (offline).
func (e *e2eCore) hostChild(machine string) (string, error) {
	pid, err := e.daemonPID(machine)
	if err != nil {
		return "", err
	}
	out, err := e.docker(machine, "bash", "-c", "ps -o pid=,args= --ppid "+pid+` | awk '$(NF-1) == "daemon" && $NF == "__host" {print $1}'`)
	return strings.TrimSpace(out), err
}

// pairHostKilled: the host child is killed (-9); paperboatd's supervisor starts a new one, which becomes ready.
func (m *mx) pairHostKilled() error {
	if err := m.pairRunning(); err != nil {
		return err
	}
	pid, err := m.hostChild(m.name)
	if err != nil || pid == "" {
		return fmt.Errorf("no host child runs (%v)", err)
	}
	if _, err := m.docker(m.name, "kill", "-9", pid); err != nil {
		return err
	}
	return waitFor(60*time.Second, func() error {
		now, err := m.hostChild(m.name)
		if err != nil || now == "" || now == pid {
			return fmt.Errorf("host child %q (%v): paperboatd has not started a new one after %s was killed", now, err, pid)
		}
		if st, err := m.serviceStatus(m.name); err != nil || !st.HostReady {
			return fmt.Errorf("the new host child is not ready: %+v (%v)", st, err)
		}
		return nil
	})
}

func (m *mx) pairDisabled() error {
	if err := m.pairRunning(); err != nil {
		return err
	}
	if _, err := m.docker(m.name, "systemctl", "disable", "paperboatd"); err != nil {
		return err
	}
	if out, _ := m.docker(m.name, "systemctl", "is-enabled", "paperboatd"); strings.TrimSpace(out) != "disabled" {
		return fmt.Errorf("paperboatd is %q after disable", strings.TrimSpace(out))
	}
	return nil
}

// --- states about the upgrade itself ---

// upgradeInterrupted kills the upgrading command (-9) once paperboatd runs a new host child (it restarted onto TO), or
// right away if the command already answered (pb update answers before paperboatd restarts), then runs the upgrade
// again. The update itself is paperboatd's: the command's death does not stop it.
func (m *mx) upgradeInterrupted() error {
	host, err := m.hostChild(m.name)
	if err != nil {
		return err
	}
	p, cancel := m.startUpgrade(m.toFile)
	defer cancel()
	if p.err != nil {
		return p.err
	}
	done := make(chan struct{})
	go func() { _ = p.cmd.Wait(); close(done) }() // killed: its exit status is the point
	deadline := time.Now().Add(2 * time.Minute)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
wait:
	for {
		select {
		case <-done:
			break wait
		case <-tick.C:
		}
		if now, err := m.hostChild(m.name); err == nil && now != "" && now != host {
			break wait
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("paperboatd never started a new host child (still %s)", host)
		}
	}
	pattern := map[string]string{"P1": "pb-cand-ok .*install", "P2": "update --from", "P3": "update --force --json"}[m.path]
	_, _ = m.docker(m.name, "pkill", "-9", "-f", pattern) // exit 1: the command had already ended; the rerun below is the check
	<-done
	// The rerun starts once paperboatd has confirmed or rolled back what the interrupted upgrade installed.
	if err := m.waitUpdateSettled(updateRolledBackWait, ""); err != nil {
		return err
	}
	var last error
	for range 2 {
		p, cancel := m.startUpgrade(m.toFile)
		last = m.finishUpgrade(p, m.toFile)
		cancel()
		if last == nil || m.path == "P2" && strings.Contains(p.out.String(), "not newer") { // the interrupted one finished
			return nil
		}
		m.t.Logf("rerun after the interruption: %v", last)
	}
	return last
}

// updateConfirmWait bounds paperboatd's confirmation of a pb update --from: the host child must stay ready for the
// 60 s stability window, and until then a second --from is refused as "already in progress" (rootupdate).
const updateConfirmWait = 150 * time.Second

// waitUpdateSettled waits (bounded) until paperboatd has no activation pending and, when result is set, its last
// update ended with it.
func (m *mx) waitUpdateSettled(limit time.Duration, result string) error {
	return waitFor(limit, func() error {
		st, err := m.updateStatus(m.name)
		if err != nil || st.ActivationPending || (result != "" && st.LastResult != result) {
			return fmt.Errorf("the upgrade is still being confirmed (%v): %+v", err, st)
		}
		return nil
	})
}

// confirmed waits for what pb update --from (P2) or the automatic updater (P3) installed to be confirmed: a P2 --from
// before that is refused as already in progress, and P3's version flips at the swap, before paperboatd restarts onto
// it. P1 answers only once it is done.
func (m *mx) confirmed() error {
	if m.path == "P1" {
		return nil
	}
	return m.waitUpdateSettled(updateConfirmWait, "updated")
}

// upgradeTwoAtOnce starts the same upgrade twice together. One must succeed and none may hang.
func (m *mx) upgradeTwoAtOnce() error {
	a, cancelA := m.startUpgrade(m.toFile)
	defer cancelA()
	b, cancelB := m.startUpgrade(m.toFile)
	defer cancelB()
	errA, errB := m.finishUpgrade(a, "a"), m.finishUpgrade(b, "b")
	m.t.Logf("two at once: first=%v second=%v", errA, errB)
	if errA != nil && errB != nil {
		return fmt.Errorf("neither of two simultaneous upgrades succeeded: %v / %v", errA, errB)
	}
	return nil
}

// upgradeOffline cuts the machine off from the server for the upgrade and restores it after.
func (m *mx) upgradeOffline() error {
	rule := []string{"OUTPUT", "-d", m.gateway, "-p", "tcp", "--dport", m.port, "-j", "REJECT", "--reject-with", "tcp-reset"}
	if _, err := m.docker(m.name, append([]string{"iptables", "-I"}, rule...)...); err != nil {
		return err
	}
	if m.path == "P3" {
		return m.automaticUpdateAfterOffline(rule)
	}
	upgradeErr := m.upgradeWith(m.toFile)
	_, ruleErr := m.docker(m.name, append([]string{"iptables", "-D"}, rule...)...)
	return errors.Join(upgradeErr, ruleErr)
}

// maintenanceSoon moves the machine's daily maintenance window to the next minute at least three minutes away and
// returns that window's start. A retime to a time already passed today waits for tomorrow (updated
// anchorMaintenanceWindow), and a window minutes ahead is what an owner who wants the update today sets.
func (m *mx) maintenanceSoon() (time.Time, error) {
	// A window that would fall after midnight is tomorrow's: wait for the machine's date to change first (at most 4 min).
	if _, err := m.run(5*time.Minute, "docker", "exec", m.ctr(m.name), "bash", "-c", `while [ "$(date +%H:%M)" \> "23:55" ]; do sleep 5; done`); err != nil {
		return time.Time{}, err
	}
	out, err := m.docker(m.name, "bash", "-c", `t=$(date -d '+3 min' +%H:%M); echo "$(date +%H:%M) $t $(date -d "$t" +%s)"`)
	fields := strings.Fields(out)
	if err != nil || len(fields) != 3 {
		return time.Time{}, fmt.Errorf("machine clock: %v: %q", err, out)
	}
	if fields[0] > fields[1] {
		return time.Time{}, fmt.Errorf("the maintenance window %s would fall tomorrow (machine time %s): rerun after midnight", fields[1], fields[0])
	}
	epoch, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	if _, err := m.pb(m.name, "update", "settings", "--auto=true", "--time", fields[1], "--json"); err != nil {
		return time.Time{}, fmt.Errorf("moving the maintenance window to %s: %w", fields[1], err)
	}
	return time.Unix(epoch, 0), nil
}

// checkedSince waits for an automatic check at or after due and returns the status it left.
func (m *mx) checkedSince(due time.Time, bound time.Duration) (updateState, error) {
	var status updateState
	err := waitFor(bound, func() (err error) {
		if status, err = m.updateStatus(m.name); err != nil {
			return err
		}
		if status.LastCheck.Before(due) {
			return fmt.Errorf("the automatic updater has not checked at its window yet (last check %v, window %v)", status.LastCheck, due)
		}
		return nil
	})
	return status, err
}

// automaticUpgrade is P3 for a running, signed-in machine: nobody runs pb update; the automatic updater installs TO
// at the machine's maintenance window.
func (m *mx) automaticUpgrade() error {
	if _, err := m.maintenanceSoon(); err != nil {
		return err
	}
	return waitFor(7*time.Minute, func() error {
		if v, err := m.pbVersion(m.name); err != nil || v != m.want {
			return fmt.Errorf("the automatic updater has not installed %s at the window: version %q (%v)", m.want, v, err)
		}
		return nil
	})
}

// noAutomaticUpdate is P3 for a state the automatic updater does not act on: a due maintenance window passes with a
// check that installs nothing and records no failure, and the version and the state stay as they were.
func (m *mx) noAutomaticUpdate(before mxSnap) error {
	due, err := m.maintenanceSoon()
	if err != nil {
		return err
	}
	status, err := m.checkedSince(due, 6*time.Minute)
	if err != nil {
		return err
	}
	if status.LastFailure != "" {
		return fmt.Errorf("the automatic updater recorded a failure on a machine it must leave: %+v", status)
	}
	after, err := m.snapshot()
	if err != nil {
		return err
	}
	if after.Version != before.Version {
		return fmt.Errorf("version %q -> %q: the automatic updater updated a machine it must leave", before.Version, after.Version)
	}
	for name, pair := range map[string][2]any{"stopped by the owner": {before.Stopped, after.Stopped}, "daemon service enablement": {before.DaemonEnable, after.DaemonEnable},
		"sign-in": {before.Auth, after.Auth}, "registration": {before.Registered, after.Registered}} {
		if pair[0] != pair[1] {
			return fmt.Errorf("%s changed: %v -> %v", name, pair[0], pair[1])
		}
	}
	if m.st.after != nil { // what the state promises beyond "unchanged" (S4/S5: still revoked on the server)
		return m.st.after(m, before, after)
	}
	return nil
}

// automaticUpdateAfterOffline is S11 for the automatic updater. Automatic installs happen in the machine's daily
// maintenance window (pb update settings --time); a retime to a time already passed today waits for tomorrow
// (updated anchorMaintenanceWindow), so the window moves to a few minutes ahead while the server is unreachable (rule).
// The check at that window cannot reach the server: it records no failure and keeps FROM, and the window stays due.
// Once the server is back the updater's own retry (DefaultRetryFloor 5 min, jittered up to 7.5) installs TO with
// nobody running pb update. Prior art: tailscale ipn/ipnlocal/local.go:716 (offline, no update).
func (m *mx) automaticUpdateAfterOffline(rule []string) (err error) {
	restored := false
	defer func() {
		if !restored {
			_, ruleErr := m.docker(m.name, append([]string{"iptables", "-D"}, rule...)...)
			err = errors.Join(err, ruleErr)
		}
	}()
	due, err := m.maintenanceSoon()
	if err != nil {
		return err
	}
	offline, err := m.checkedSince(due, 6*time.Minute)
	if err != nil {
		return err
	}
	version, err := m.pbVersion(m.name)
	if err != nil {
		return err
	}
	if offline.LastFailure != "" || version == m.want || !offline.NextCheck.After(offline.LastCheck) {
		return fmt.Errorf("offline automatic check: version %s, status %+v; want FROM, no failure and a retry", version, offline)
	}
	if _, err := m.docker(m.name, append([]string{"iptables", "-D"}, rule...)...); err != nil {
		return err
	}
	restored = true
	// The updater's own retry time, then a download and an activation. Both the settings wake and the window check ran
	// offline, so the retry backoff doubled (main d6516384a7: up to ~15 min, past a fixed 12-minute wait); read it.
	wait := time.Until(offline.NextCheck) + 6*time.Minute
	if wait < 6*time.Minute || wait > 25*time.Minute {
		return fmt.Errorf("offline automatic check: next check %v is not a retry", offline.NextCheck)
	}
	return waitFor(wait, func() error {
		if v, err := m.pbVersion(m.name); err != nil || v != m.want {
			return fmt.Errorf("the automatic update has not applied %s once back online: version %q (%v)", m.want, v, err)
		}
		return nil
	})
}

// upgradeNetworkDown drops all of the machine's egress but loopback for the upgrade (no network at all, not only
// the server) and restores it after.
func (m *mx) upgradeNetworkDown() error {
	rule := []string{"OUTPUT", "!", "-o", "lo", "-m", "comment", "--comment", "e2e-s11n", "-j", "DROP"}
	if _, err := m.docker(m.name, append([]string{"iptables", "-I"}, rule...)...); err != nil {
		return err
	}
	upgradeErr := m.upgradeWith(m.toFile)
	_, ruleErr := m.docker(m.name, append([]string{"iptables", "-D"}, rule...)...)
	return errors.Join(upgradeErr, ruleErr)
}

func (m *mx) backOnline(before, after mxSnap) error {
	return waitFor(120*time.Second, func() error {
		_, data, err := m.api(http.MethodGet, "/v1/machines/"+url.PathEscape(m.id), "")
		if err != nil {
			return err
		}
		if online, _ := data["online"].(bool); !online {
			return fmt.Errorf("the machine is not back online on the server: %v", data["state"])
		}
		return nil
	})
}

// upgradeAfterDowngrade goes to TO, back to FROM, then to TO again, checking the version at each step.
func (m *mx) upgradeAfterDowngrade() error {
	if err := m.putBuild(m.name, "pb"); err != nil {
		return err
	}
	for _, step := range []struct{ file, version string }{{m.toFile, candidateVersion("ok")}, {buildPath("pb"), "dev-e2e"}, {m.toFile, candidateVersion("ok")}} {
		if err := m.upgradeWith(step.file); err != nil {
			return fmt.Errorf("to %s: %w", step.version, err)
		}
		if err := waitFor(60*time.Second, func() error {
			if v, err := m.pbVersion(m.name); err != nil || v != step.version {
				return fmt.Errorf("version %q (%v), want %q", v, err, step.version)
			}
			return nil
		}); err != nil {
			return err
		}
		if err := m.confirmed(); err != nil {
			return fmt.Errorf("to %s: %w", step.version, err)
		}
	}
	return nil
}

// --- the server, as the console's session reaches it ---

func (m *mx) cleanup() {
	for _, id := range m.created.ids { // frees the seats; a revoked one answers an error
		_, _, _ = m.api(http.MethodPost, "/v1/machines/"+url.PathEscape(id)+"/disconnect", "")
	}
	_, _ = m.run(time.Minute, "docker", "rm", "-f", m.ctr(m.name))
}

// api calls the server as the matrix account's console session: the status and the response's data object.
func (e *e2eCore) api(method, path, body string) (int, map[string]any, error) {
	return e.apiAs(e.matrixAuth, method, path, body)
}

// apiAs calls the server as the console session a.
func (e *e2eCore) apiAs(a *mxAuth, method, path, body string) (int, map[string]any, error) {
	status, raw, err := e.rawAs(a, method, path, body)
	var out struct{ Data map[string]any }
	_ = json.Unmarshal(raw, &out)
	return status, out.Data, err
}

// rawAs is apiAs with the whole answer, whatever shape its data has.
func (e *e2eCore) rawAs(a *mxAuth, method, path, body string) (int, []byte, error) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, e.serverURL()+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	// The server rotates an old session's cookies on a request (the old ones then answer 401): one request at a
	// time, each response's new cookies replace the stored ones.
	a.mu.Lock()
	defer a.mu.Unlock()
	request.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: a.session})
	request.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: a.csrf})
	request.Header.Set(auth.CSRFHeaderName, a.csrf)
	request.Header.Set("Origin", e.serverURL())
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", hex.EncodeToString(key))
	response, err := e.serverClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	for _, c := range response.Cookies() {
		switch c.Name {
		case auth.SessionCookieName:
			a.session = c.Value
		case auth.CSRFCookieName:
			a.csrf = c.Value
		}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, raw, err
}

func (m *mx) mintToken() (string, error) { return m.e2eCore.mintToken(m.matrixAuth) }

// mintToken issues an enrollment token (10 min lifetime) for the account of session a, right before its use.
func (e *e2eCore) mintToken(a *mxAuth) (string, error) {
	status, data, err := e.apiAs(a, http.MethodPost, "/v1/machine-enrollments", `{}`)
	token, _ := data["bootstrap_token"].(string)
	if err != nil || status >= 300 || token == "" {
		return "", fmt.Errorf("enrollment token: status %d: %v", status, err)
	}
	return token, nil
}

// adopt takes the machine this cell paired last (not one it already knows) as its machine.
func (m *mx) adopt() error {
	return waitFor(60*time.Second, func() error { // a sign-in or a pairing finishes enrolling in the background
		id, err := m.machineID()
		if err == nil {
			m.id = id
			m.created.add(id)
		}
		return err
	})
}

func (m *mx) machineID() (string, error) {
	status, data, err := m.api(http.MethodGet, "/v1/machines?q="+url.QueryEscape(m.name), "")
	if err != nil || status >= 300 {
		return "", fmt.Errorf("machine list: status %d: %v", status, err)
	}
	items, _ := data["items"].([]any)
	for _, item := range items {
		if machine, _ := item.(map[string]any); machine["alias"] == m.name {
			if id, _ := machine["id"].(string); id != "" && !m.created.has(id) {
				return id, nil
			}
		}
	}
	return "", fmt.Errorf("%s is not in the machine list: %v", m.name, data)
}

// doctor: pb doctor answers and names no failed install, sign-in or pairing. It exits 1 for a machine that needs
// action (stopped, signed out, revoked), which is the state, not a setup failure.
func (m *mx) doctor() error {
	out, runErr := m.pbBound(2*time.Minute, m.name, "doctor", "--json")
	var report struct {
		Overall          string
		Checks           []struct{ Code, Status string }
		LastSetupFailure *struct{ Operation, Stage, Cause string } `json:"last_setup_failure"`
	}
	if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &report); err != nil {
		return fmt.Errorf("pb doctor --json: %v (run: %v): %q", err, runErr, lastBytes(out, 300))
	}
	m.t.Logf("doctor: overall %s, checks %+v", report.Overall, report.Checks)
	if f := report.LastSetupFailure; f != nil {
		return fmt.Errorf("pb doctor reports a setup failure: %+v", *f)
	}
	return nil
}

func (m *mx) followUp() error {
	if m.st.follow != nil {
		return m.st.follow(m)
	}
	return m.reachable()
}

// reachable: the server sees the machine online again.
func (m *mx) reachable() error {
	return waitFor(90*time.Second, func() error {
		_, data, err := m.api(http.MethodGet, "/v1/machines/"+url.PathEscape(m.id), "")
		if err != nil {
			return err
		}
		if online, _ := data["online"].(bool); !online {
			return fmt.Errorf("the machine is not online on the server: %v", data["state"])
		}
		return nil
	})
}

// startWorks: a stopped machine starts as `pb daemon start` does, and the server sees it.
func (m *mx) startWorks() error {
	if err := m.userService("start"); err != nil {
		return err
	}
	return m.reachable()
}

// loginAgain is what the product tells a revoked machine to do (pb login adds the computer again); `pb pair` refuses
// over the revoked machine's registration. The new enrollment ends the owner's stop: the machine is online after it.
func (m *mx) loginAgain() error {
	if err := m.loginWorks(); err != nil {
		return err
	}
	if err := m.adopt(); err != nil {
		return err
	}
	if stopped, err := m.stoppedByOwner(m.name); err != nil || stopped {
		return fmt.Errorf("stopped_by_owner is %v (%v) after pb login enrolled the machine again", stopped, err)
	}
	return m.reachable()
}

// pairAgain pairs the installed pb of a machine that was never paired with a fresh enrollment token.
func (m *mx) pairAgain() error {
	token, err := m.mintToken()
	if err != nil {
		return err
	}
	if err := m.pairToken(m.name, token); err != nil {
		return err
	}
	if err := m.adopt(); err != nil {
		return err
	}
	return m.reachable()
}

// joinByPairing: `pb pair` without the guard on a computer that belongs nowhere changes pb to the server's version first
// and joins as that pb. With a terminal (-t), so that pb asks sudo for the change itself, as a person's pair does.
func (m *mx) joinByPairing() error {
	token, err := m.mintToken()
	if err != nil {
		return err
	}
	out, err := m.runPair(m.name, token, 8*time.Minute, "-t") // the change is confirmed after a one-minute stability window
	if err != nil {
		return err
	}
	var result struct{ OK bool }
	if json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &result) != nil || !result.OK || !strings.Contains(out, "This server runs "+m.want) {
		return fmt.Errorf("pair answered: %s", lastBytes(out, 1200))
	}
	if v, err := m.pbVersion(m.name); err != nil || v != m.want {
		return fmt.Errorf("version %q (%v) after pairing, want %q", v, err, m.want)
	}
	if err := m.lastUpdate(m.name, "updated", m.want); err != nil {
		return err
	}
	if err := m.adopt(); err != nil {
		return err
	}
	return m.reachable()
}

// syncBuffer is a writer a command fills while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var deviceCode = regexp.MustCompile(`Code: (\S+)`)

// loginWorks signs the machine in again as a user does: pb login prints a code, the console session approves it.
func (m *mx) loginWorks() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	base := append([]string{"exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt"}, keepVersion()...)
	base = append(base, m.ctr(m.name), "/usr/local/bin/pb", "login", "--no-browser")
	cmd := exec.CommandContext(ctx, "docker", base...)
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return err
	}
	var code string
	if err := waitFor(60*time.Second, func() error {
		if found := deviceCode.FindStringSubmatch(out.String()); found != nil {
			code = found[1]
			return nil
		}
		return fmt.Errorf("pb login printed no code yet: %q", lastBytes(out.String(), 300))
	}); err != nil {
		cancel()
		_ = cmd.Wait()
		return err
	}
	if status, _, err := m.api(http.MethodPost, "/v1/auth/device/requests/"+url.PathEscape(code)+"/approve", `{}`); err != nil || status >= 300 {
		cancel()
		_ = cmd.Wait()
		return fmt.Errorf("approve the login code: status %d: %v", status, err)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("pb login after the approval: %w: %s", err, lastBytes(out.String(), 400))
	}
	if status, _ := m.pb(m.name, "auth", "status"); !strings.Contains(status, "Signed in as") {
		return fmt.Errorf("pb auth status after pb login: %q", lastBytes(status, 300))
	}
	return nil
}
