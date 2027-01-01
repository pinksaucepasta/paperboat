//go:build !windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// serverRecordCommandName is the hidden `pb uninstall` step root runs as the login user to remove the record.
const serverRecordCommandName = "__server-record"

// serverRecordLoginUser is the account whose sign-in removes this computer's record when root runs pb uninstall: root's credential store holds no sign-in, and pb accepts the login user's
// credential files only from that account's processes. ok is false when this is not root or root is the login user.
var serverRecordLoginUser = func() (statedir.Install, bool) {
	if os.Geteuid() != 0 || usermode.Enabled() {
		return statedir.Install{}, false
	}
	record, err := statedir.ReadInstall()
	return record, err == nil && record.UID > 0 && record.GID >= 0
}

// removeServerRecordAs runs the hidden step as account and returns its notice ("" when the record is gone).
var removeServerRecordAs = func(c *command.Context, account statedir.Install) string {
	executable, err := os.Executable()
	if err != nil {
		return serverRecordKept(fmt.Sprintf("it failed (%v)", err))
	}
	ctx, cancel := context.WithTimeout(c.Context, 2*uninstallServerRecordTimeout)
	defer cancel()
	output, err := loginUserStep(ctx, c, executable, account, serverRecordCommandName).Output()
	if err != nil {
		return serverRecordKept(fmt.Sprintf("it failed (%v)", err))
	}
	return strings.TrimSpace(string(output))
}

// loginUserStep is a hidden `pb uninstall` step as the login user. It carries the selected configuration and server, and of root's environment only what reaching
// the server needs; the login user's session bus, when it runs, holds a desktop keyring sign-in.
func loginUserStep(ctx context.Context, c *command.Context, executable string, account statedir.Install, step string) *exec.Cmd {
	arguments := []string{"uninstall", step}
	for _, name := range []string{"config", "server"} {
		value := c.String(name)
		if name == "config" && value != "" {
			if absolute, err := filepath.Abs(value); err == nil {
				value = absolute // the step runs in /: a relative path would name another file
			}
		}
		if value != "" {
			arguments = append(arguments, "--"+name, value)
		}
	}
	child := exec.CommandContext(ctx, executable, arguments...)
	child.Dir = "/"
	child.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + account.Home, "USER=" + account.LoginUser, "LOGNAME=" + account.LoginUser}
	runtimeDir := fmt.Sprintf("/run/user/%d", account.UID)
	if info, err := os.Stat(runtimeDir + "/bus"); err == nil && info.Sys().(*syscall.Stat_t).Uid == uint32(account.UID) {
		child.Env = append(child.Env, "XDG_RUNTIME_DIR="+runtimeDir, "DBUS_SESSION_BUS_ADDRESS=unix:path="+runtimeDir+"/bus")
	}
	for _, key := range []string{"LANG", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(key); ok {
			child.Env = append(child.Env, key+"="+value)
		}
	}
	child.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(account.UID), Gid: uint32(account.GID), Groups: []uint32{uint32(account.GID)}}}
	return child
}
