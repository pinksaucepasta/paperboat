//go:build darwin || linux

package managedssh

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

const (
	managedAuthorizedKeyMarker = "paperboat-managed-ssh-v1:"
	maxAuthorizedKeysBytes     = 4 << 20
)

var ErrAuthorizedKeysConflict = errors.New("managed SSH authorized_keys reconciliation conflict")

type AuthorizedKeysResult struct {
	Changed bool
	Count   int
}

// ReconcileAuthorizedKeys makes the Paperboat lines of the owner's authorized_keys trust exactly caKeys for
// certificates carrying principal (wire.CATrustOptions, bridgeOnly: Host.BridgeOnly). The file is the owner's, so only the owner logs in by it.
func ReconcileAuthorizedKeys(home string, ownerUID uint32, caKeys []string, principal string, bridgeOnly bool) (AuthorizedKeysResult, error) {
	if !filepath.IsAbs(home) || len(caKeys) > wire.MaxUserCAs || len(caKeys) > 0 && !wire.ValidCAPrincipal(principal) {
		return AuthorizedKeysResult{}, ErrAuthorizedKeysConflict
	}
	home = filepath.Clean(home)
	if err := validateOwnedDirectory(home, ownerUID, false); err != nil {
		return AuthorizedKeysResult{}, err
	}
	sshDirectory := filepath.Join(home, ".ssh")
	createdDirectory := false
	if err := os.Mkdir(sshDirectory, 0o700); err == nil {
		createdDirectory = true
	} else if !os.IsExist(err) {
		return AuthorizedKeysResult{}, fmt.Errorf("create .ssh directory: %w", err)
	}
	if createdDirectory {
		if err := os.Chown(sshDirectory, int(ownerUID), -1); err != nil {
			return AuthorizedKeysResult{}, fmt.Errorf("own .ssh directory: %w", err)
		}
	}
	if err := validateOwnedDirectory(sshDirectory, ownerUID, true); err != nil {
		return AuthorizedKeysResult{}, err
	}
	directoryFD, err := openOwnSSHDirectory(sshDirectory, ownerUID)
	if err != nil {
		return AuthorizedKeysResult{}, fmt.Errorf("open .ssh directory: %w", err)
	}
	defer unix.Close(directoryFD)
	unlock, err := lockAuthorizedKeys(directoryFD, ownerUID)
	if err != nil {
		return AuthorizedKeysResult{}, err
	}
	defer unlock()

	existing, err := readAuthorizedKeysAt(directoryFD, ownerUID)
	if err != nil {
		return AuthorizedKeysResult{}, err
	}
	managed, err := canonicalManagedAuthorizedKeys(caKeys, principal, bridgeOnly)
	if err != nil {
		return AuthorizedKeysResult{}, err
	}
	next, err := replaceManagedAuthorizedKeys(existing, managed)
	if err != nil {
		return AuthorizedKeysResult{}, err
	}
	result := AuthorizedKeysResult{Changed: !bytes.Equal(existing, next), Count: len(managed)}
	if !result.Changed {
		return result, nil
	}
	if err := writeAuthorizedKeysAt(directoryFD, ownerUID, next, 0o600); err != nil {
		return AuthorizedKeysResult{}, err
	}
	verified, err := readAuthorizedKeysAt(directoryFD, ownerUID)
	if err != nil || !bytes.Equal(verified, next) {
		return AuthorizedKeysResult{}, errors.Join(ErrAuthorizedKeysConflict, err)
	}
	return result, nil
}

// RemoveManagedAuthorizedKeys takes Paperboat's lines out of owner's authorized_keys at an uninstall and leaves every
// other line and the file's mode as they are. Paperboat never writes through a link: our line behind one is an error.
func RemoveManagedAuthorizedKeys(home string, ownerUID uint32) error {
	directoryFD, err := openSSHDirectoryForRemoval(home, ownerUID)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(directoryFD)
	unlock, err := lockAuthorizedKeys(directoryFD, ownerUID)
	if err != nil {
		return err
	}
	defer unlock()
	existing, mode, err := readForRemoval(directoryFD, "authorized_keys", ownerUID, maxAuthorizedKeysBytes)
	if errors.Is(err, unix.ELOOP) {
		return managedKeyBehindLink(filepath.Join(home, ".ssh", "authorized_keys"), ownerUID)
	}
	if errors.Is(err, unix.ENOENT) || existing != nil && !bytes.Contains(existing, []byte(managedAuthorizedKeyMarker)) {
		return nil
	}
	if err != nil {
		return err
	}
	next, err := replaceManagedAuthorizedKeys(existing, nil)
	if err != nil {
		return err
	}
	return writeAuthorizedKeysAt(directoryFD, ownerUID, next, mode)
}

// managedKeyBehindLink fails when the file link leads to holds our line, naming both. A file the owner cannot read
// passes: sshd reads it as the owner too, so no line in it lets anybody in.
func managedKeyBehindLink(link string, ownerUID uint32) error {
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return nil
	}
	value, _, _ := readForRemoval(unix.AT_FDCWD, target, ownerUID, maxAuthorizedKeysBytes)
	if !bytes.Contains(value, []byte(managedAuthorizedKeyMarker)) {
		return nil
	}
	return fmt.Errorf("%w: %s is a link and was not changed; delete the line containing %s from %s", ErrAuthorizedKeysConflict, link, managedAuthorizedKeyMarker, target)
}

// RemoveByHand says which lines of Paperboat to delete from home's ~/.ssh when the uninstall could not.
func RemoveByHand(home string) string {
	directory := filepath.Join(home, ".ssh")
	return fmt.Sprintf("delete the line containing `%s` from %s and the line containing `%s` from %s, if they are there "+
		"(if the file is a link, from the file it points to)", managedAuthorizedKeyMarker, filepath.Join(directory, "authorized_keys"),
		openSSHIncludeMarker, filepath.Join(directory, "config"))
}

// readForRemoval reads the owner's file in ~/.ssh that Paperboat's part is taken out of, and its mode. Others may read
// it; when others may write to it, or it is someone else's, the error comes with the content.
func readForRemoval(directoryFD int, name string, ownerUID uint32, limit int64) ([]byte, uint32, error) {
	fd, err := unix.Openat(directoryFD, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, 0, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, 0, ErrAuthorizedKeysConflict
	}
	value, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(value)) > limit || bytes.IndexByte(value, 0) >= 0 {
		return nil, 0, ErrAuthorizedKeysConflict
	}
	if stat.Uid != ownerUID || stat.Mode&0o022 != 0 {
		return value, 0, ErrAuthorizedKeysConflict
	}
	return value, uint32(stat.Mode) & 0o777, nil
}

// openOwnSSHDirectory opens owner's ~/.ssh and checks what it opened: where others can write the home
// (ownerpath.ContainerVolume), another directory can take its place after any check by name.
func openOwnSSHDirectory(directory string, ownerUID uint32) (int, error) {
	fd, stat, err := openSSHDirectoryOf(directory, ownerUID)
	if err == nil && stat.Mode&0o777 != 0o700 {
		return -1, errors.Join(ErrAuthorizedKeysConflict, unix.Close(fd))
	}
	return fd, err
}

// openSSHDirectoryForRemoval opens owner's ~/.ssh to take Paperboat's files out of it. Like OpenSSH it asks only that
// nobody else can write there. Every Paperboat writer leaves its lock behind, so a refused ~/.ssh (others can write to
// it or to the home, the owner cannot, another owner, a link) without one never held anything of Paperboat: unix.ENOENT, nothing to take out.
func openSSHDirectoryForRemoval(home string, ownerUID uint32) (int, error) {
	if !filepath.IsAbs(home) {
		return -1, ErrOpenSSHConfigConflict
	}
	home = filepath.Clean(home)
	directory := filepath.Join(home, ".ssh")
	fd, stat, err := openSSHDirectoryOf(directory, ownerUID)
	if err == nil && (stat.Mode&0o022 != 0 || validateOwnedDirectory(home, ownerUID, false) != nil) {
		fd, err = -1, errors.Join(ErrAuthorizedKeysConflict, unix.Close(fd))
	}
	if err == nil {
		if err = unix.Access(directory, unix.W_OK|unix.X_OK); err != nil { // 0500, or mounted read-only
			fd, err = -1, errors.Join(err, unix.Close(fd))
		}
	}
	if err != nil && !slices.ContainsFunc(managedLocks, func(name string) bool {
		_, err := os.Lstat(filepath.Join(directory, name))
		return !errors.Is(err, os.ErrNotExist)
	}) {
		return -1, unix.ENOENT
	}
	return fd, err
}

func openSSHDirectoryOf(directory string, ownerUID uint32) (fd int, stat unix.Stat_t, err error) {
	fd, err = unix.Open(directory, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, stat, err
	}
	if err := unix.Fstat(fd, &stat); err != nil {
		return -1, stat, errors.Join(err, unix.Close(fd))
	}
	if stat.Uid != ownerUID {
		return -1, stat, errors.Join(ErrAuthorizedKeysConflict, unix.Close(fd))
	}
	return fd, stat, nil
}

// OwnAuthorizedKeys is owner's ~/.ssh/authorized_keys, read without following links and only while .ssh is owner's and
// closed to others: whoever can write the home itself cannot put keys of their own there.
func OwnAuthorizedKeys(home string, ownerUID uint32) ([]byte, error) {
	directory := filepath.Join(home, ".ssh")
	fd, err := openOwnSSHDirectory(directory, ownerUID)
	if err != nil {
		return nil, fmt.Errorf("open .ssh directory: %w", err)
	}
	defer unix.Close(fd)
	return readAuthorizedKeysAt(fd, ownerUID)
}

// lockAuthorizedKeys holds the lock every Paperboat writer of authorized_keys takes, until the returned unlock.
func lockAuthorizedKeys(directoryFD int, ownerUID uint32) (unlock func(), resultErr error) {
	lockFD, created, err := openAuthorizedKeysLock(directoryFD)
	if err != nil {
		return nil, fmt.Errorf("open authorized_keys lock: %w", err)
	}
	defer func() {
		if resultErr != nil {
			_ = unix.Close(lockFD)
		}
	}()
	if created {
		if err := unix.Fchown(lockFD, int(ownerUID), -1); err != nil {
			return nil, fmt.Errorf("own authorized_keys lock: %w", err)
		}
		if err := unix.Fchmod(lockFD, 0o600); err != nil {
			return nil, fmt.Errorf("protect authorized_keys lock: %w", err)
		}
	}
	if err := secureOwnedFileDescriptor(lockFD, ownerUID); err != nil {
		return nil, fmt.Errorf("validate authorized_keys lock: %w", err)
	}
	if err := unix.Flock(lockFD, unix.LOCK_EX); err != nil {
		return nil, fmt.Errorf("lock authorized_keys: %w", err)
	}
	return func() {
		_ = unix.Flock(lockFD, unix.LOCK_UN)
		_ = unix.Close(lockFD)
	}, nil
}

func openAuthorizedKeysLock(directoryFD int) (int, bool, error) {
	fd, err := unix.Openat(directoryFD, ".paperboat-authorized-keys.lock", unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err == nil {
		return fd, true, nil
	}
	if !errors.Is(err, unix.EEXIST) {
		return -1, false, err
	}
	fd, err = unix.Openat(directoryFD, ".paperboat-authorized-keys.lock", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	return fd, false, err
}

func canonicalManagedAuthorizedKeys(values []string, principal string, bridgeOnly bool) ([]string, error) {
	result := make([]string, 0, len(values))
	seen := make(map[[32]byte]bool, len(values))
	for _, value := range values {
		public, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(value))
		if err != nil || public.Type() != ssh.KeyAlgoED25519 || len(options) != 0 || len(strings.TrimSpace(string(rest))) != 0 || strings.ContainsAny(comment, "\r\n\x00") {
			return nil, ErrAuthorizedKeysConflict
		}
		fingerprint := sha256.Sum256(public.Marshal())
		if seen[fingerprint] {
			return nil, ErrAuthorizedKeysConflict
		}
		seen[fingerprint] = true
		canonical := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public)))
		result = append(result, wire.CATrustOptions(principal, bridgeOnly)+" "+canonical+" "+managedAuthorizedKeyMarker+hex.EncodeToString(fingerprint[:]))
	}
	slices.Sort(result)
	return result, nil
}

func replaceManagedAuthorizedKeys(existing []byte, managed []string) ([]byte, error) {
	result := make([]byte, 0, len(existing)+len(managed)*128)
	for _, line := range bytes.SplitAfter(existing, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		if !bytes.Contains(line, []byte(managedAuthorizedKeyMarker)) {
			result = append(result, line...)
			continue
		}
		trimmed := bytes.TrimSuffix(line, []byte{'\n'})
		trimmed = bytes.TrimSuffix(trimmed, []byte{'\r'})
		public, comment, options, rest, err := ssh.ParseAuthorizedKey(trimmed)
		// A managed line is ours with our options or some of them edited out: it is replaced.
		if err != nil || public.Type() != ssh.KeyAlgoED25519 || !managedOptions(options) || len(strings.TrimSpace(string(rest))) != 0 {
			return nil, ErrAuthorizedKeysConflict
		}
		fingerprint := sha256.Sum256(public.Marshal())
		if comment != managedAuthorizedKeyMarker+hex.EncodeToString(fingerprint[:]) {
			return nil, ErrAuthorizedKeysConflict
		}
	}
	if len(managed) > 0 {
		if len(result) > 0 && result[len(result)-1] != '\n' {
			result = append(result, '\n')
		}
		for _, line := range managed {
			result = append(result, line...)
			result = append(result, '\n')
		}
	}
	return result, nil
}

// managedOptions: our options (wire.CATrustOptions), any principal, each at most once, some possibly edited out, and
// a from= that is wire.CATrustFromBridge or names only loopback addresses. A from= reaching beyond
// loopback is someone else's edit and a conflict.
func managedOptions(options []string) bool {
	seen := map[string]bool{}
	for _, option := range options {
		kind := option
		if principal, ok := strings.CutPrefix(option, `principals="`); ok && strings.HasSuffix(principal, `"`) && wire.ValidCAPrincipal(strings.TrimSuffix(principal, `"`)) {
			kind = "principals"
		} else if option == wire.CATrustFromBridge || loopbackFrom(option) {
			kind = "from"
		} else if option != "cert-authority" {
			return false
		}
		if seen[kind] {
			return false
		}
		seen[kind] = true
	}
	return true
}

// loopbackFrom: a from="..." option whose every pattern is a loopback address or a prefix inside 127.0.0.0/8 or ::1.
func loopbackFrom(option string) bool {
	list, ok := strings.CutPrefix(option, `from="`)
	if !ok || !strings.HasSuffix(list, `"`) {
		return false
	}
	loopback := netip.MustParsePrefix("127.0.0.0/8")
	for _, pattern := range strings.Split(strings.TrimSuffix(list, `"`), ",") {
		prefix, err := netip.ParsePrefix(pattern)
		if err != nil {
			address, addressErr := netip.ParseAddr(pattern)
			if addressErr != nil {
				return false
			}
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		if !(prefix.Addr().Is4() && prefix.Bits() >= 8 && loopback.Contains(prefix.Addr())) && !(prefix.Addr() == netip.IPv6Loopback() && prefix.Bits() == 128) {
			return false
		}
	}
	return true
}

func validateOwnedDirectory(path string, ownerUID uint32, strictMode bool) error {
	if !strictMode && ownerpath.ContainerVolume(path) {
		return nil // the home of a runAsNonRoot pod; .ssh in it is checked like any other
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	modeValid := info.Mode().Perm()&0o022 == 0
	if strictMode {
		modeValid = info.Mode().Perm() == 0o700
	}
	if !ok || !info.IsDir() || stat.Uid != ownerUID || !modeValid {
		return ErrAuthorizedKeysConflict
	}
	return nil
}

func secureOwnedFileDescriptor(fd int, ownerUID uint32) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Uid != ownerUID || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o777 != 0o600 {
		return ErrAuthorizedKeysConflict
	}
	return nil
}

func readAuthorizedKeysAt(directoryFD int, ownerUID uint32) ([]byte, error) {
	fd, err := unix.Openat(directoryFD, "authorized_keys", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open authorized_keys: %w", err)
	}
	file := os.NewFile(uintptr(fd), "authorized_keys")
	defer file.Close()
	if err := secureOwnedFileDescriptor(fd, ownerUID); err != nil {
		return nil, fmt.Errorf("validate authorized_keys: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAuthorizedKeysBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read authorized_keys: %w", err)
	}
	if len(data) > maxAuthorizedKeysBytes || bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrAuthorizedKeysConflict
	}
	return data, nil
}

func writeAuthorizedKeysAt(directoryFD int, ownerUID uint32, value []byte, mode uint32) error {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	temporary := ".paperboat-authorized-keys-" + hex.EncodeToString(random[:])
	fd, err := unix.Openat(directoryFD, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("create authorized_keys replacement: %w", err)
	}
	cleanup := true
	defer func() {
		_ = unix.Close(fd)
		if cleanup {
			_ = unix.Unlinkat(directoryFD, temporary, 0)
		}
	}()
	if err := unix.Fchmod(fd, mode); err != nil {
		return err
	}
	if err := unix.Fchown(fd, int(ownerUID), -1); err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), temporary)
	if _, err := file.Write(value); err != nil {
		return fmt.Errorf("write authorized_keys replacement: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync authorized_keys replacement: %w", err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	fd = -1
	if err := unix.Renameat(directoryFD, temporary, directoryFD, "authorized_keys"); err != nil {
		return fmt.Errorf("publish authorized_keys replacement: %w", err)
	}
	cleanup = false
	if err := unix.Fsync(directoryFD); err != nil {
		return fmt.Errorf("sync .ssh directory: %w", err)
	}
	return nil
}
