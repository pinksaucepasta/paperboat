//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"

	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/spf13/cobra"
)

// uninstallAccount is an account whose own Paperboat files pb uninstall removes.
type uninstallAccount struct {
	uid, gid   int
	name, home string
}

// findUninstallOperator is the operator account root's uninstall also cleans up after: the install record's, else
// sudo's caller (a half-finished install has no record). nil when root is the operator or this is not root.
var findUninstallOperator = func() *uninstallAccount {
	if os.Geteuid() != 0 {
		return nil
	}
	uid, err := hostinstall.RecordedOperatorUID()
	if err != nil {
		uid, err = strconv.Atoi(os.Getenv("SUDO_UID"))
	}
	if err != nil || uid <= 0 {
		return nil
	}
	return lookupUninstallAccount(uid)
}

func lookupUninstallAccount(uid int) *uninstallAccount {
	found, err := user.LookupId(strconv.Itoa(uid))
	if err != nil || found.HomeDir == "" {
		return nil
	}
	gid, err := strconv.Atoi(found.Gid)
	if err != nil {
		return nil
	}
	return &uninstallAccount{uid: uid, gid: gid, name: found.Username, home: found.HomeDir}
}

// enter points the user directories at account until the returned function restores them. sudo keeps the caller's
// HOME on macOS and not with -H, so each account's files are named from the account database, not from sudo.
func (account uninstallAccount) enter() (restore func()) {
	set := map[string]string{"HOME": account.home, "USER": account.name, "LOGNAME": account.name,
		"XDG_CONFIG_HOME": "", "XDG_STATE_HOME": "", "XDG_DATA_HOME": "", "XDG_CACHE_HOME": "", "XDG_RUNTIME_DIR": "", "DBUS_SESSION_BUS_ADDRESS": ""}
	previous := map[string]*string{}
	for key, value := range set {
		if old, ok := os.LookupEnv(key); ok {
			previous[key] = &old
		} else {
			previous[key] = nil
		}
		if value == "" {
			_ = os.Unsetenv(key)
		} else {
			_ = os.Setenv(key, value)
		}
	}
	xdg.Reload() // userpaths reads directories computed from the environment
	return func() {
		defer xdg.Reload()
		for key, old := range previous {
			if old == nil {
				_ = os.Unsetenv(key)
			} else {
				_ = os.Setenv(key, *old)
			}
		}
	}
}

// removeServerRecordAsOperator removes this computer's record in a pb of the operator's own: pb accepts the
// operator's credential files only from that account's processes, and this process stays root for the rest.
var removeServerRecordAsOperator = func(command *cobra.Command, operator uninstallAccount) string {
	executable, err := os.Executable()
	if err != nil {
		return serverRecordKept(fmt.Sprintf("it failed (%v)", err))
	}
	ctx, cancel := context.WithTimeout(command.Context(), 2*uninstallServerRecordTimeout)
	defer cancel()
	output, err := operatorServerRecordCommand(ctx, command, executable, operator).Output()
	if err != nil {
		return serverRecordKept(fmt.Sprintf("it failed (%v)", err))
	}
	return strings.TrimSpace(string(output))
}

// operatorServerRecordCommand carries the selected configuration and server, and of root's environment only what
// reaching the server needs.
func operatorServerRecordCommand(ctx context.Context, command *cobra.Command, executable string, operator uninstallAccount) *exec.Cmd {
	arguments := []string{"uninstall", operatorServerRecordName}
	for _, name := range []string{"config", "server"} {
		if flag := command.Flags().Lookup(name); flag != nil && flag.Changed {
			arguments = append(arguments, "--"+name, flag.Value.String())
		}
	}
	child := exec.CommandContext(ctx, executable, arguments...)
	child.Dir = "/"
	child.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + operator.home, "USER=" + operator.name, "LOGNAME=" + operator.name}
	for _, key := range []string{"LANG", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(key); ok {
			child.Env = append(child.Env, key+"="+value)
		}
	}
	child.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(operator.uid), Gid: uint32(operator.gid), Groups: []uint32{uint32(operator.gid)}}}
	return child
}

// becomeAccount drops this process to account for good (Go applies it to every thread). Replaced in tests, as is
// the daemon address cleanup.
var becomeAccount = func(account uninstallAccount) error {
	if err := syscall.Setgroups([]int{account.gid}); err != nil {
		return err
	}
	if err := syscall.Setgid(account.gid); err != nil {
		return err
	}
	return syscall.Setuid(account.uid)
}

var cleanupOperatorAddresses = daemonrpc.CleanupUnusedAddresses

// removeOperatorState removes the operator's own files as the operator, so root never deletes inside a tree that
// account controls. It must be the last removal: the process keeps the operator's identity afterwards.
func removeOperatorState(command *cobra.Command, operator uninstallAccount, preserved []string) error {
	if err := becomeAccount(operator); err != nil {
		return err
	}
	defer operator.enter()()
	uid := uint32(operator.uid)
	_, hookErr := envhook.RemoveFromRCFiles(operator.home)
	_, configErr := managedssh.UninstallOpenSSHConfig(operator.home, uid)
	return errors.Join(hookErr, configErr,
		managedssh.UninstallManagedIdentityPublicKey(operator.home, uid), managedssh.UninstallManagedCertificates(operator.home, uid),
		cleanupOperatorAddresses(context.WithoutCancel(command.Context())), purgeUserPaperboatState(command, preserved))
}
