//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func runGated(t *testing.T, token string, euid int, args ...string) (ran bool, reexec *installedOperator, err error) {
	t.Helper()
	restore := fakeOperatorInstall(t, token, euid)
	defer restore()
	runAsOperator = func(operator installedOperator) error { reexec = &operator; return nil }
	root := newRootCommand()
	target, _, findErr := root.Find(args)
	if findErr != nil {
		t.Fatal(findErr)
	}
	target.RunE = func(*cobra.Command, []string) error { ran = true; return nil }
	target.Run = nil
	root.SetArgs(args)
	root.SetOut(new(nopWriter))
	root.SetErr(new(nopWriter))
	err = root.Execute()
	return ran, reexec, err
}

type nopWriter struct{}

func (*nopWriter) Write(p []byte) (int, error) { return len(p), nil }

func installedToken(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "hostd.token")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// nonRootTokenOwner returns the uid owning token; run as root it hands the token to nobody (65534) first,
// since a root-owned token means a root operator, which the gate and update admit by design.
func nonRootTokenOwner(t *testing.T, token string) int {
	t.Helper()
	if os.Geteuid() != 0 {
		return os.Geteuid()
	}
	if err := os.Lchown(token, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	return 65534
}

func TestOperatorGateRefusesOtherAccountBeforeRunning(t *testing.T) {
	token := installedToken(t)
	for _, args := range [][]string{{"status"}, {"login"}, {"setup"}, {"pair"}, {"service", "install"}} {
		ran, reexec, err := runGated(t, token, os.Geteuid()+1, args...)
		if ran || reexec != nil {
			t.Fatalf("%v: command ran for a non-operator", args)
		}
		var usage usageError
		want := `Paperboat on this computer is set up for the account "alice". Ask alice or an administrator.`
		if !errors.As(err, &usage) || usage.publicMessage != want {
			t.Fatalf("%v: error = %v, want %q", args, err, want)
		}
	}
}

func TestOperatorGatePassesOperatorAndExemptCommands(t *testing.T) {
	token := installedToken(t)
	if ran, _, err := runGated(t, token, os.Geteuid(), "status"); err != nil || !ran {
		t.Fatalf("operator: ran=%v err=%v", ran, err)
	}
	for _, name := range []string{"version", "doctor", "uninstall", "update"} {
		if ran, _, err := runGated(t, token, os.Geteuid()+1, name); err != nil || !ran {
			t.Fatalf("%s: ran=%v err=%v", name, ran, err)
		}
	}
}

// The updater runs `candidate --json --version`, as root under sudo pb update: it must answer there, not be refused
// or re-run as the operator (who cannot enter root's staging directory).
func TestOperatorGateLeavesTheVersionQuestionOpen(t *testing.T) {
	token := installedToken(t)
	for _, euid := range []int{0, os.Geteuid() + 1} {
		restore := fakeOperatorInstall(t, token, euid)
		runAsOperator = func(installedOperator) error { t.Fatalf("euid %d: re-run as the operator", euid); return nil }
		for _, args := range [][]string{{"--json", "--version"}, {"--version"}, {"-v"}} {
			if err := earlyOperatorGate(args); err != nil {
				t.Errorf("euid %d %v: %v", euid, args, err)
			}
		}
		restore()
	}
	restore := fakeOperatorInstall(t, token, os.Geteuid()+1)
	defer restore()
	if err := earlyOperatorGate([]string{"--json"}); err == nil {
		t.Fatal("bare pb was not gated")
	}
}

func TestOperatorGateNoInstallNoGate(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "hostd.token")
	if ran, _, err := runGated(t, missing, os.Geteuid()+1, "status"); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
}

func TestOperatorGateRootActsForInstalledOperator(t *testing.T) {
	t.Setenv("SUDO_USER", "mallory")
	t.Setenv("SUDO_UID", "4242")
	token := installedToken(t)
	owner := nonRootTokenOwner(t, token)
	_, reexec, err := runGated(t, token, 0, "status")
	if err != nil || reexec == nil || reexec.uid != owner || reexec.name != "alice" {
		t.Fatalf("root: reexec=%+v err=%v", reexec, err)
	}
	if _, reexec, _ := runGated(t, token, 0, "install"); reexec != nil {
		t.Fatal("install must stay root")
	}
}

func TestOperatorGateRootKeepsRootForServiceControls(t *testing.T) {
	token := installedToken(t)
	nonRootTokenOwner(t, token)
	for _, args := range [][]string{{"service", "start"}, {"service", "restart"}} {
		ran, reexec, err := runGated(t, token, 0, args...)
		if err != nil || !ran || reexec != nil {
			t.Fatalf("%v: ran=%v reexec=%v err=%v", args, ran, reexec, err)
		}
	}
}

func TestOperatorGateRefusesUnreadableToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "hostd.token")
	if err := os.WriteFile(token, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root can stat through mode 0")
	}
	if ran, _, err := runGated(t, token, os.Geteuid()+1, "status"); ran || err == nil {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
}

// fakeOperatorInstall points the gate at token (the install root is a missing path unless a test sets it).
func fakeOperatorInstall(t *testing.T, token string, euid int) func() {
	oldPath, oldMarker, oldRoot, oldEUID, oldLookup, oldRun := operatorTokenPath, operatorMarkerPath, operatorInstallRoot, operatorEUID, lookupOperator, runAsOperator
	operatorTokenPath = func() string { return token }
	operatorMarkerPath = func() string { return filepath.Join(filepath.Dir(token), "no-marker.json") }
	operatorInstallRoot = func() string { return filepath.Join(filepath.Dir(token), "no-install-root") }
	operatorEUID = func() int { return euid }
	lookupOperator = func(int) (string, string) { return "alice", "/home/alice" }
	runAsOperator = func(installedOperator) error { t.Fatal("unexpected re-exec"); return nil }
	return func() {
		operatorTokenPath, operatorMarkerPath, operatorInstallRoot, operatorEUID, lookupOperator, runAsOperator = oldPath, oldMarker, oldRoot, oldEUID, oldLookup, oldRun
	}
}

func TestOperatorGateFailsClosed(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "hostd.token")
	// An install root without a token, and a symlinked token, are installs whose operator cannot be trusted.
	restore := fakeOperatorInstall(t, missing, os.Geteuid()+1)
	operatorInstallRoot = func() string { return dir }
	if err := enforceOperatorGateFor(t, "status"); err == nil {
		t.Fatal("install root without token admitted a non-root account")
	}
	restore()
	target := installedToken(t)
	link := filepath.Join(dir, "link.token")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	owner := nonRootTokenOwner(t, target)
	restore = fakeOperatorInstall(t, link, owner)
	defer restore()
	if err := enforceOperatorGateFor(t, "status"); err == nil {
		t.Fatal("symlinked token admitted")
	}
	// Root is admitted as root on an untrusted install (it can read the token anyway), never re-run as its owner.
	operatorEUID = func() int { return 0 }
	if err := enforceOperatorGateFor(t, "status"); err != nil {
		t.Fatalf("root refused on an untrusted install: %v", err)
	}
}

func enforceOperatorGateFor(t *testing.T, args ...string) error {
	t.Helper()
	command, _, err := newRootCommand().Find(args)
	if err != nil {
		t.Fatal(err)
	}
	return enforceOperatorGate(command)
}

// The gate runs from mainExit for every command, so no command's own PersistentPreRunE can skip it.
func TestEarlyOperatorGateCoversEveryVisibleCommand(t *testing.T) {
	restore := fakeOperatorInstall(t, installedToken(t), os.Geteuid()+1)
	defer restore()
	var walk func(command *cobra.Command, path []string)
	count := 0
	walk = func(command *cobra.Command, path []string) {
		for _, child := range command.Commands() {
			next := append(append([]string{}, path...), child.Name())
			if !operatorGateApplies(child) {
				continue
			}
			count++
			if err := earlyOperatorGate(next); err == nil {
				t.Errorf("%v is not gated", next)
			}
			walk(child, next)
		}
	}
	walk(newRootCommand(), nil)
	if count < 20 {
		t.Fatalf("only %d commands gated", count)
	}
	for _, args := range [][]string{{"env", "hook", "--emit"}, {"status"}} {
		if err := earlyOperatorGate(args); err == nil {
			t.Fatalf("%v not gated", args)
		}
	}
	if err := earlyOperatorGate([]string{"daemon", "__runtime-hostd"}); err != nil {
		t.Fatalf("service entry point gated: %v", err)
	}
}

func TestOperatorChildIdentityAndMinimalEnvironment(t *testing.T) {
	old := operatorCredential
	defer func() { operatorCredential = old }()
	operatorCredential = func(uid int) (string, string, uint32, []uint32, error) {
		return "alice", "/home/alice", 1001, []uint32{1001, 27, 998}, nil
	}
	t.Setenv("PAPERBOAT_SERVER", "https://evil.test")
	t.Setenv("XDG_CONFIG_HOME", "/root/.config")
	t.Setenv("SUDO_USER", "mallory")
	t.Setenv("LANG", "C.UTF-8")
	child, name, err := operatorChild("/usr/local/bin/pb", []string{"status"}, installedOperator{uid: 1001, name: "alice"})
	if err != nil || name != "alice" {
		t.Fatal(name, err)
	}
	credential := child.SysProcAttr.Credential
	if credential.Uid != 1001 || credential.Gid != 1001 || len(credential.Groups) != 3 || credential.Groups[2] != 998 {
		t.Fatalf("credential %+v", credential)
	}
	want := map[string]bool{"PATH=/usr/bin:/bin:/usr/sbin:/sbin": true, "HOME=/home/alice": true, "USER=alice": true, "LOGNAME=alice": true, "LANG=C.UTF-8": true}
	for _, entry := range child.Env {
		key, _, _ := strings.Cut(entry, "=")
		if !want[entry] && key != "TERM" {
			t.Fatalf("unexpected environment entry %q", entry)
		}
	}
}

// After `pb install` and before pairing there is a marker but no hostd token: the operator's `pb pair` passes and
// other accounts are refused by name.
func TestOperatorGateMarkerBeforePairing(t *testing.T) {
	dir := t.TempDir()
	operator := os.Geteuid() + 7
	marker := filepath.Join(dir, "operator.json")
	if err := os.WriteFile(marker, []byte(`{"account":"alice","uid":`+strconv.Itoa(operator)+`}`), 0o644); err != nil {
		t.Fatal(err)
	}
	restore := fakeOperatorInstall(t, filepath.Join(dir, "hostd.token"), operator)
	defer restore()
	oldOwner := operatorMarkerOwner
	defer func() { operatorMarkerOwner = oldOwner }()
	operatorMarkerOwner = os.Geteuid() // stands in for root ownership
	operatorInstallRoot = func() string { return dir }
	operatorMarkerPath = func() string { return marker }
	if err := enforceOperatorGateFor(t, "pair"); err != nil {
		t.Fatalf("operator pair refused: %v", err)
	}
	operatorEUID = func() int { return operator + 1 }
	var usage usageError
	err := enforceOperatorGateFor(t, "pair")
	if !errors.As(err, &usage) || usage.publicMessage != operatorGateMessage("alice") {
		t.Fatalf("other account: %v", err)
	}
	// A group/other-writable or wrongly owned marker is untrusted; with no token the install fails closed.
	if err := os.Chmod(marker, 0o666); err != nil {
		t.Fatal(err)
	}
	operatorEUID = func() int { return operator }
	if err := enforceOperatorGateFor(t, "pair"); err == nil {
		t.Fatal("writable marker trusted")
	}
}

func TestOperatorGateMarkerNamesOperatorForOthers(t *testing.T) {
	old := operatorMarkerPath
	defer func() { operatorMarkerPath = old }()
	for _, path := range []string{"/etc/passwd"} { // a root-owned 0644 regular file that is not a marker
		operatorMarkerPath = func() string { return path }
		if _, err := operatorFromMarker(); err == nil {
			t.Fatalf("%s accepted as a marker", path)
		}
	}
}

// SU1: a second account running `pb install` on an existing install gets the gate message, not a later failure;
// the first install stays open, the operator may reinstall, and root stays root.
func TestOperatorGateInstallOnExistingInstall(t *testing.T) {
	token := installedToken(t)
	ran, reexec, err := runGated(t, token, os.Geteuid()+1, "install")
	var usage usageError
	if ran || reexec != nil || !errors.As(err, &usage) || usage.publicMessage != operatorGateMessage("alice") {
		t.Fatalf("second account: ran=%v err=%v", ran, err)
	}
	if ran, _, err := runGated(t, token, os.Geteuid(), "install"); !ran || err != nil {
		t.Fatalf("operator reinstall: ran=%v err=%v", ran, err)
	}
	if ran, reexec, err := runGated(t, token, 0, "install"); !ran || reexec != nil || err != nil {
		t.Fatalf("root: ran=%v reexec=%v err=%v", ran, reexec, err)
	}
	missing := filepath.Join(t.TempDir(), "hostd.token")
	if ran, _, err := runGated(t, missing, os.Geteuid()+1, "install"); !ran || err != nil {
		t.Fatalf("first install: ran=%v err=%v", ran, err)
	}
}

// After `pb reset` the install root keeps the CLI but the state directory (marker, token) is gone: a normal
// account's `pb install` is a first install; other commands stay refused, and a present state directory still gates.
func TestOperatorGateInstallAfterResetResidue(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "libexec")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	restore := fakeOperatorInstall(t, filepath.Join(state, "hostd.token"), os.Geteuid()+1)
	defer restore()
	operatorMarkerPath = func() string { return filepath.Join(state, "operator.json") }
	operatorInstallRoot = func() string { return root }
	if err := enforceOperatorGateFor(t, "install"); err != nil {
		t.Fatalf("install over reset residue refused: %v", err)
	}
	if err := enforceOperatorGateFor(t, "status"); err == nil {
		t.Fatal("status over reset residue admitted")
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := enforceOperatorGateFor(t, "install"); err == nil {
		t.Fatal("install with a state directory but no marker or token admitted")
	}
}

// Before install there is no operator to act for: `sudo pb X` is refused with the exact commands, while install,
// administrator commands, exempt commands, a root login (no SUDO_UID) and an unprivileged run go ahead.
func TestOperatorGateRefusesSudoBeforeInstall(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "hostd.token")
	t.Setenv("SUDO_UID", "4242")
	ran, _, err := runGated(t, missing, 0, "status")
	if ran || err == nil || !strings.Contains(err.Error(), "`pb status` without sudo") || !strings.Contains(err.Error(), "sudo pb install") {
		t.Fatalf("sudo pb status before install: ran=%v err=%v", ran, err)
	}
	for _, args := range [][]string{{"install"}, {"service", "start"}, {"pair", "pbr_abc"}, {"doctor"}, {"set"}} {
		if ran, _, err := runGated(t, missing, 0, args...); err != nil || !ran {
			t.Fatalf("%v: ran=%v err=%v", args, ran, err)
		}
	}
	if ran, _, err := runGated(t, missing, os.Geteuid()+1, "status"); err != nil || !ran {
		t.Fatalf("unprivileged: ran=%v err=%v", ran, err)
	}
	t.Setenv("SUDO_UID", "")
	if ran, _, err := runGated(t, missing, 0, "status"); err != nil || !ran {
		t.Fatalf("root login: ran=%v err=%v", ran, err)
	}
}

// `sudo pb pair pbr_…` and `sudo pb service status` run as root: as the operator paperboatd would ask for sudo again.
func TestOperatorGateRootKeepsRootForAdminCommands(t *testing.T) {
	token := installedToken(t)
	nonRootTokenOwner(t, token)
	for _, args := range [][]string{{"pair", "pbr_abc"}, {"service", "status"}, {"set"}} {
		if ran, reexec, err := runGated(t, token, 0, args...); err != nil || !ran || reexec != nil {
			t.Fatalf("%v: ran=%v reexec=%v err=%v", args, ran, reexec, err)
		}
	}
}
