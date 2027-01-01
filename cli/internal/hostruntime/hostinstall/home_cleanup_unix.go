//go:build linux || darwin

package hostinstall

// Home cleanup on uninstall: root never opens a path in a home directory, so Uninstall runs
// `pb daemon __userdir home-cleanup` as the login user (runAsLoginUser: uid, gid, every supplementary group, a fresh
// environment, cwd = home), and that process calls CleanUserHome.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownedpaths"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
)

// ErrLoginUserGone means the recorded login user no longer exists; its home is left alone.
var ErrLoginUserGone = errors.New("the recorded login user no longer exists")

// CleanUserHome removes what pb created in the calling account's home: the shell hook line (envhook), pb's unchanged skill
// for AI agents (agentskill), the SSH config
// include, pb's managed identity and certificates and its ~/.ssh locks (managedssh), the local root the machine guard put in the
// account's browser certificate stores (Linux NSS: Chrome, Firefox), pb's files in the account's configuration and cache
// folders (ownedpaths), and the Inbox only when it holds no user file
// (inbox.Settle). It runs as the login user and refuses to run for another account's home. Nothing follows a link:
// each helper checks the file it edits (owner = the home's owner, no symlink).
func CleanUserHome() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	home = filepath.Clean(home)
	info, err := os.Lstat(home)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	euid := os.Geteuid()
	if !info.IsDir() || !ok || int(stat.Uid) != euid {
		return fmt.Errorf("home cleanup refused: %s is not a directory owned by this account (uid %d)", home, euid)
	}
	var result error
	if _, err := envhook.RemoveFromRCFiles(home); err != nil {
		result = errors.Join(result, fmt.Errorf("shell hook: %w", err))
	}
	if err := removeAgentSkill(home); err != nil {
		result = errors.Join(result, fmt.Errorf("skill for AI agents: %w", err))
	}
	if _, err := managedssh.UninstallOpenSSHConfig(home, uint32(euid)); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH config include: %w", err))
	}
	if err := errors.Join(managedssh.UninstallManagedIdentityPublicKey(home, uint32(euid)), managedssh.UninstallManagedCertificates(home, uint32(euid))); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH identity: %w", err))
	}
	if err := managedssh.RemoveManagedAuthorizedKeys(home, uint32(euid)); err != nil {
		result = errors.Join(result, fmt.Errorf("Paperboat's line in ~/.ssh/authorized_keys: %w", err))
	}
	proxyCtx, cancelProxy := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelProxy()
	if err := privateproxyconfig.Restore(proxyCtx, statedir.RuntimeDir()); err != nil { // macOS: the guard's purge does it
		result = errors.Join(result, fmt.Errorf("desktop proxy setting (put it back in your desktop's network settings): %w", err))
	}
	// After the writers stopped (Uninstall stops every process first) and after the two steps above, which take them.
	locksCtx, cancelLocks := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLocks()
	if err := managedssh.CleanupUnusedLocks(locksCtx, home, uint32(euid)); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH locks: %w", err))
	}
	// Bounded below cleanHomeAsLoginUser's 30 s for this process; each NSS write needs 10 s of it (nssWriteBudget).
	trustCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var kept []string
	if err := cleanupBrowserTrust(trustCtx); err != nil {
		result = errors.Join(result, fmt.Errorf("browser certificate trust: %w", err))
		if receipts, pathErr := userpaths.Config("machineguard"); pathErr == nil {
			kept = append(kept, receipts) // the next uninstall undoes the trust from them
		}
	}
	received, err := inbox.DefaultPath()
	if err != nil {
		return errors.Join(result, err)
	}
	for _, folder := range userpaths.Folders() {
		if err := ownedpaths.Remove(folder, append(kept, received)); err != nil {
			result = errors.Join(result, fmt.Errorf("Paperboat's files in %s: %w", folder, err))
		}
	}
	inbox.Settle([]string{received}) // a non-empty Inbox stays: it holds received files
	return result
}

// cleanupBrowserTrust is machineguard.CleanupUserTrust (only Linux has per-account stores); tests replace it.
var cleanupBrowserTrust = machineguard.CleanupUserTrust

// loginIdentity is the login user as the account database knows it now: uid and gid from the root-owned record,
// supplementary groups and the shell from the database.
type loginIdentity struct {
	uid, gid uint32
	groups   []uint32
	name     string
	home     string
}

func lookupLoginAccount(record statedir.Install) (loginIdentity, error) {
	if usermode.Enabled() && record.UID == os.Geteuid() { // the caller itself, who may have no account in this container
		return loginIdentity{uid: uint32(record.UID), gid: uint32(record.GID), name: record.LoginUser, home: record.Home}, nil
	}
	account, err := user.LookupId(strconv.Itoa(record.UID))
	if err != nil {
		return loginIdentity{}, fmt.Errorf("%w (%s, uid %d)", ErrLoginUserGone, record.LoginUser, record.UID)
	}
	if account.Username != record.LoginUser {
		return loginIdentity{}, fmt.Errorf("%w: uid %d is now %q, not %q", ErrLoginUserGone, record.UID, account.Username, record.LoginUser)
	}
	result := loginIdentity{uid: uint32(record.UID), gid: uint32(record.GID), name: account.Username, home: account.HomeDir}
	if ids, err := account.GroupIds(); err == nil {
		for _, id := range ids {
			if gid, err := strconv.ParseUint(id, 10, 32); err == nil {
				result.groups = append(result.groups, uint32(gid))
			}
		}
	}
	return result, nil
}

// runAsLoginUser runs binary with args as the recorded login user, bounded: full identity drop (uid, gid, all
// supplementary groups), its own session, a fresh environment from the account record, cwd = home, no inherited
// files. As a non-root caller (user mode) it runs as the caller itself.
func runAsLoginUser(ctx context.Context, binary string, record statedir.Install, limit time.Duration, args ...string) error {
	if info, err := os.Lstat(binary); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is missing", binary)
	}
	account, err := lookupLoginAccount(record)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	command := execCommand(ctx, binary, args...)
	command.Env = []string{"HOME=" + account.home, "USER=" + account.name, "LOGNAME=" + account.name, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	if lang := os.Getenv("LANG"); lang != "" && !strings.ContainsAny(lang, "\x00\n") {
		command.Env = append(command.Env, "LANG="+lang)
	}
	command.Dir = account.home
	if info, err := os.Stat(account.home); err != nil || !info.IsDir() {
		command.Dir = "/"
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if os.Geteuid() == 0 && account.uid != 0 {
		command.SysProcAttr.Credential = &syscall.Credential{Uid: account.uid, Gid: account.gid, Groups: statedir.CredentialGroups(account.gid, account.groups)}
	}
	command.WaitDelay = 2 * time.Second
	output, err := command.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if len(detail) > 256 {
			detail = detail[:256]
		}
		return fmt.Errorf("%s %s: %w (%s)", filepath.Base(binary), strings.Join(args, " "), err, detail)
	}
	return nil
}

// LoginUserOutput runs the installed pb with args and returns its output. A pb started by root becomes the login user
// itself for every command that touches a home (cmd/pb/login_user.go).
func LoginUserOutput(ctx context.Context, executable string, args ...string) ([]byte, error) {
	return execCommand(ctx, executable, args...).Output()
}

// execCommand is exec.CommandContext; a variable for tests.
var execCommand = exec.CommandContext
