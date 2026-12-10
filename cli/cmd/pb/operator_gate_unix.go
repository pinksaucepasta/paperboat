//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// Seams for tests: the caller's uid and an account's name.
var (
	operatorEUID = os.Geteuid
	operatorName = accountName
)

// installedOperator reports whether this account is the install's login user, from the owner of user/: root makes
// Base() (root-owned, closed to others) and hands user/ to the recorded login user (statedir.Ensure), so any account
// can read who it is without reading root/. ErrNotInstalled when Base() is absent. In user mode Base() is the
// caller's own state home (usermode.TrustedOwner), so the caller is the login user and the gate passes.
func installedOperator() (self bool, name string, err error) {
	base, err := os.Lstat(statedir.Base())
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", statedir.ErrNotInstalled
	}
	if err != nil {
		return false, "", err
	}
	stat, ok := base.Sys().(*syscall.Stat_t)
	if !ok || !base.IsDir() || !usermode.TrustedOwner(stat.Uid) || base.Mode().Perm()&0o022 != 0 {
		return false, "", fmt.Errorf("%s is not a directory owned by root and closed to others", statedir.Base())
	}
	dir, err := os.Lstat(statedir.UserDir())
	if err != nil {
		return false, "", err
	}
	owner, ok := dir.Sys().(*syscall.Stat_t)
	if !ok || !dir.IsDir() {
		return false, "", fmt.Errorf("%s is not a directory (a link or a file is in its place)", statedir.UserDir())
	}
	if int(owner.Uid) == operatorEUID() {
		return true, "", nil
	}
	return false, operatorName(int(owner.Uid)), nil
}

// accountName names uid from the account database; a CGO-less macOS build cannot read Open Directory, so it asks
// /usr/bin/id.
func accountName(uid int) string {
	id := strconv.Itoa(uid)
	if account, err := user.LookupId(id); err == nil {
		return account.Username
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "/usr/bin/id", "-nu", id).Output(); err == nil {
		if name := strings.TrimSpace(string(output)); name != "" {
			return name
		}
	}
	return "the account with user id " + id
}
