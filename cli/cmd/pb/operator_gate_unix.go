//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/spf13/cobra"
)

// installedOperator returns the system install's operator account from the owner of the root-installed hostd token
// (stat needs no access to the file). ok is false when there is no system install.
type installedOperator struct {
	uid  int
	name string
}

var (
	operatorTokenPath   = hostinstall.HostdTokenPath
	operatorMarkerPath  = hostinstall.OperatorMarkerPath
	operatorMarkerOwner = 0 // root; tests that run unprivileged substitute their own uid
	operatorInstallRoot = func() string {
		layout, err := service.DefaultLayout(runtime.GOOS)
		if err != nil {
			return "/nonexistent"
		}
		return layout.InstallRoot
	}
	operatorEUID   = os.Geteuid
	lookupOperator = func(uid int) (name, home string) {
		if account, err := user.LookupId(strconv.Itoa(uid)); err == nil {
			return account.Username, account.HomeDir
		}
		if output, err := exec.Command("/usr/bin/id", "-nu", strconv.Itoa(uid)).Output(); err == nil { // CGO-less macOS
			if name := strings.TrimSpace(string(output)); name != "" {
				return name, ""
			}
		}
		return strconv.Itoa(uid), ""
	}
	runAsOperator = reexecAsOperator
)

// operatorFromMarker reads the public operator marker the install writes: it must be a regular, root-owned file
// that only root can write, holding {"account","uid"}.
func operatorFromMarker() (installedOperator, error) {
	path := operatorMarkerPath()
	info, err := os.Lstat(path)
	if err != nil {
		return installedOperator{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(stat.Uid) != operatorMarkerOwner || info.Mode().Perm()&0o022 != 0 || info.Size() > 4<<10 {
		return installedOperator{}, errors.New("operator marker is not a root-owned regular file")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return installedOperator{}, err
	}
	var marker struct {
		Account string `json:"account"`
		UID     *int   `json:"uid"`
	}
	if err := json.Unmarshal(body, &marker); err != nil || marker.UID == nil || *marker.UID < 0 || marker.Account == "" {
		return installedOperator{}, errors.New("operator marker is invalid")
	}
	return installedOperator{uid: *marker.UID, name: marker.Account}, nil
}

// operatorFromToken names the operator from the owner of the hostd token pairing creates.
func operatorFromToken() (installedOperator, error) {
	info, err := os.Lstat(operatorTokenPath())
	if err != nil {
		return installedOperator{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return installedOperator{}, errors.New("hostd token is not a regular file")
	}
	name, _ := lookupOperator(int(stat.Uid))
	return installedOperator{uid: int(stat.Uid), name: name}, nil
}

// findInstalledOperator takes the operator from the marker, then the token. installed=false only when neither
// exists and there is no install root; an install whose operator cannot be trusted returns err (refused).
func findInstalledOperator() (operator installedOperator, installed bool, err error) {
	operator, markerErr := operatorFromMarker()
	if markerErr == nil {
		return operator, true, nil
	}
	operator, tokenErr := operatorFromToken()
	if tokenErr == nil {
		return operator, true, nil
	}
	if errors.Is(markerErr, fs.ErrNotExist) && errors.Is(tokenErr, fs.ErrNotExist) {
		if _, rootErr := os.Lstat(operatorInstallRoot()); errors.Is(rootErr, fs.ErrNotExist) {
			return installedOperator{}, false, nil // clearly no install
		}
	}
	return installedOperator{}, true, errors.Join(markerErr, tokenErr)
}

// operatorStateGone reports that the root-owned state directory holding the marker and the hostd token is absent:
// what `pb reset` leaves (it keeps only the CLI under the install root). A fresh `pb install` over that residue is a
// first install, as over Tailscale leftovers; any other command stays fail-closed.
func operatorStateGone() bool {
	for _, path := range []string{operatorMarkerPath(), operatorTokenPath()} {
		if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

// enforceOperatorGate runs before any sign-in, server call, file write or daemon dial. On a computer with a system
// install only the operator and root may use commands that need the daemon or the enrollment; root (sudo) acts
// for the operator by running pb again as that account.
func enforceOperatorGate(command *cobra.Command) error {
	if !operatorGateApplies(command) && !operatorGateIsInstall(command) {
		return nil
	}
	operator, installed, err := findInstalledOperator()
	euid := operatorEUID()
	if !installed && euid == 0 && sudoInvoker() > 0 && !operatorGateIsInstall(command) && !operatorGateStaysRoot(command) {
		return localArgumentError(sudoBeforeInstallMessage(command))
	}
	if !installed || operatorGateIsInstall(command) && operatorStateGone() {
		return nil
	}
	if euid == 0 && (err != nil || operator.uid == 0 || operatorGateStaysRoot(command) || operatorGateIsInstall(command)) {
		return nil
	}
	if err != nil {
		return localArgumentError(operatorGateMessage(""))
	}
	if euid == operator.uid {
		return nil
	}
	if euid == 0 {
		return runAsOperator(operator)
	}
	return localArgumentError(operatorGateMessage(operator.name))
}

// sudoInvoker is the uid of the account that ran this root pb through sudo, or 0.
func sudoInvoker() int {
	uid, err := strconv.Atoi(os.Getenv("SUDO_UID"))
	if err != nil || uid < 0 {
		return 0
	}
	return uid
}

// operatorCredential resolves the operator's primary gid and every supplementary group from the account database
// (os/user). A CGO-less macOS build cannot read Open Directory, so there it asks /usr/bin/id; macOS setgroups takes
// at most 16 groups (NGROUPS), so only there the list is cut.
var operatorCredential = func(uid int) (name, home string, gid uint32, groups []uint32, err error) {
	if account, lookupErr := user.LookupId(strconv.Itoa(uid)); lookupErr == nil {
		primary, parseErr := strconv.ParseUint(account.Gid, 10, 32)
		if parseErr != nil {
			return "", "", 0, nil, parseErr
		}
		ids, groupErr := account.GroupIds()
		if groupErr != nil && runtime.GOOS != "darwin" {
			return "", "", 0, nil, groupErr
		}
		for _, id := range ids {
			if value, parseErr := strconv.ParseUint(id, 10, 32); parseErr == nil {
				groups = append(groups, uint32(value))
			}
		}
		name, home, gid = account.Username, account.HomeDir, uint32(primary)
	} else if runtime.GOOS == "darwin" {
		id := func(flag string) (string, error) {
			output, err := exec.Command("/usr/bin/id", flag, strconv.Itoa(uid)).Output()
			return strings.TrimSpace(string(output)), err
		}
		var gidText, groupText string
		if name, err = id("-nu"); err != nil {
			return "", "", 0, nil, err
		}
		if gidText, err = id("-g"); err != nil {
			return "", "", 0, nil, err
		}
		primary, parseErr := strconv.ParseUint(gidText, 10, 32)
		if parseErr != nil {
			return "", "", 0, nil, parseErr
		}
		gid, home = uint32(primary), "/Users/"+name
		if groupText, err = id("-G"); err == nil {
			for _, field := range strings.Fields(groupText) {
				if value, parseErr := strconv.ParseUint(field, 10, 32); parseErr == nil {
					groups = append(groups, uint32(value))
				}
			}
		}
	} else {
		return "", "", 0, nil, lookupErr
	}
	if runtime.GOOS == "darwin" && len(groups) > 16 {
		groups = groups[:16]
	}
	if name == "" || home == "" {
		return "", "", 0, nil, errors.New("operator account has no name or home")
	}
	return name, home, gid, groups, nil
}

// operatorEnvironment is the whole environment the operator's pb gets: nothing of root's but the terminal and locale.
func operatorEnvironment(name, home string, parent []string) []string {
	environment := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + home, "USER=" + name, "LOGNAME=" + name}
	for _, entry := range parent {
		key, _, _ := strings.Cut(entry, "=")
		if key == "LANG" || key == "TERM" {
			environment = append(environment, entry)
		}
	}
	return environment
}

// operatorChild builds the operator's pb process (uid, gid, groups, minimal environment).
func operatorChild(executable string, args []string, operator installedOperator) (*exec.Cmd, string, error) {
	name, home, gid, groups, err := operatorCredential(operator.uid)
	if err != nil {
		return nil, "", fmt.Errorf("pb could not resolve the operator account %s: %w", operator.name, err)
	}
	child := exec.Command(executable, args...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = operatorEnvironment(name, home, os.Environ())
	child.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(operator.uid), Gid: gid, Groups: groups}}
	return child, name, nil
}

// reexecAsOperator runs this pb again as the operator and exits with its status; SIGINT/SIGTERM are forwarded.
func reexecAsOperator(operator installedOperator) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	child, name, err := operatorChild(executable, os.Args[1:], operator)
	if err != nil {
		return err
	}
	if err := child.Start(); err != nil {
		return fmt.Errorf("pb could not start as %s: %w", name, err)
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for received := range signals {
			_ = child.Process.Signal(received)
		}
	}()
	err = child.Wait()
	signal.Stop(signals)
	close(signals)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		return fmt.Errorf("pb could not start as %s: %w", name, err)
	}
	os.Exit(0)
	return nil
}
