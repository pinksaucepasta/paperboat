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
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Seams for tests: the caller's uid, an account's name, and the owner a system Base() must have (root).
var (
	operatorEUID      = os.Geteuid
	operatorName      = accountName
	operatorBaseOwner = uint32(0)
)

// installedOperator reports whether this account is the system install's login user, from the owner of user/: root
// makes Base() (root-owned, closed to others) and hands user/ to the recorded login user (statedir.Ensure), so any
// account can read who it is without reading root/. ErrNotInstalled when there is no system Base(): then a user-mode
// process keeps its own state home, and nothing else is installed. With a system install, user mode is gated too.
func installedOperator() (self bool, name string, err error) {
	baseDir := operatorSystemBase()
	base, err := os.Lstat(baseDir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", statedir.ErrNotInstalled
	}
	if err != nil {
		return false, "", err
	}
	stat, ok := base.Sys().(*syscall.Stat_t)
	if !ok || !base.IsDir() || stat.Uid != operatorBaseOwner || base.Mode().Perm()&0o022 != 0 {
		return false, "", fmt.Errorf("%s is not a directory owned by root and closed to others", baseDir)
	}
	userDir := filepath.Join(baseDir, "user")
	dir, err := os.Lstat(userDir)
	if err != nil {
		return false, "", err
	}
	owner, ok := dir.Sys().(*syscall.Stat_t)
	if !ok || !dir.IsDir() {
		return false, "", fmt.Errorf("%s is not a directory (a link or a file is in its place)", userDir)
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
