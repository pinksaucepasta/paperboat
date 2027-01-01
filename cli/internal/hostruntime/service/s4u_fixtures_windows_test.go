//go:build windows && paperboat_native_e2e

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// What the logged-out owner's child must manage (the checks of runS4UChildChecks) and the fixtures it works on. The owner prepares them
// in TestNativeS4UPrepareOwner, run by cli/tools/windows-s4u-qualification.ps1 through a password logon, before the LocalSystem launch.
const (
	s4uFixturesEnv      = "PAPERBOAT_S4U_FIXTURES"
	s4uNetworkEnv       = "PAPERBOAT_S4U_NETWORK"
	s4uProtectedEnv     = "PAPERBOAT_S4U_PROTECTED"
	s4uDescendantMarker = "descendant"

	s4uDPAPIValue       = "paperboat-s4u-dpapi-v1"
	s4uSecondDPAPIValue = "paperboat-s4u-migrated-v1"
	s4uFileSecretValue  = "paperboat-s4u-file-secret-v2"
	s4uEFSValue         = "paperboat-s4u-efs-v1"
)

var s4uCheckNames = []string{"dpapi", "dpapi_second", "file_secret_store", "efs", "git", "network", "proxy_setting", "service_binary_protected"}

func s4uDPAPIRef(fixtures string, second bool) string {
	if second {
		return fixtures + `#dpapi-second`
	}
	return fixtures + `#dpapi`
}

// TestNativeS4UPrepareOwner runs as the owner after a real password logon (unelevated, profile loaded) and prepares what the
// logged-out child must later use: two machine-scope DPAPI credentials through the production KeyringStore (owned by the owner), a
// file for EFS and a Git repository.
func TestNativeS4UPrepareOwner(t *testing.T) {
	owner, fixtures := *s4uOwnerSIDFlag, *s4uFixturesFlag
	if !validServiceSID(owner) || !filepath.IsAbs(fixtures) {
		t.Fatal("-s4u-owner-sid and an absolute -s4u-fixtures are required")
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil || user.User.Sid.String() != owner || token.IsElevated() {
		t.Fatalf("the preparation must run as the owner %s, unelevated: %v", owner, err)
	}
	// The environment may be the launcher's: the production store resolves LocalAppData from it, so use the owner's own folders.
	localAppData, err := token.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT)
	if err != nil || !filepath.IsAbs(localAppData) {
		t.Fatalf("resolve the owner's LocalAppData: %v", err)
	}
	profile, err := token.KnownFolderPath(windows.FOLDERID_Profile, windows.KF_FLAG_DEFAULT)
	if err != nil || !filepath.IsAbs(profile) {
		t.Fatalf("resolve the owner's profile: %v", err)
	}
	t.Setenv("LOCALAPPDATA", filepath.Clean(localAppData))
	t.Setenv("USERPROFILE", filepath.Clean(profile))
	t.Setenv("HOME", filepath.Clean(profile))

	keyring := config.KeyringStore{}
	for _, secret := range []struct {
		ref, value string
	}{{s4uDPAPIRef(fixtures, false), s4uDPAPIValue}, {s4uDPAPIRef(fixtures, true), s4uSecondDPAPIValue}} {
		if err := keyring.Set(secret.ref, secret.value); err != nil {
			t.Fatalf("create the owner's KeyringStore credential: %v", err)
		}
		digest := sha256.Sum256([]byte(secret.ref))
		stored := filepath.Join(localAppData, "Paperboat", "credentials", hex.EncodeToString(digest[:])+".dpapi")
		if !windowssecurity.OwnerMatchesSID(stored, user.User.Sid) {
			t.Fatalf("the KeyringStore file %s is not owned by the owner %s", stored, owner)
		}
	}
	efsFile := filepath.Join(fixtures, "efs.txt")
	if err := os.WriteFile(efsFile, []byte(s4uEFSValue), 0o600); err != nil {
		t.Fatalf("write the EFS fixture: %v", err)
	}
	// The owner's password logon creates the owner's EFS key; an S4U logon (no password) could not.
	if output, err := exec.Command("cipher.exe", "/E", "/A", efsFile).CombinedOutput(); err != nil || !s4uEncrypted(efsFile) {
		t.Fatalf("encrypt the EFS fixture as the owner: %v: %s", err, output)
	}
	repository := filepath.Join(fixtures, "repository")
	if err := os.Mkdir(repository, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, "fixture.txt"), []byte("paperboat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("Git is required on the test machine: %v", err)
	}
	for _, args := range [][]string{
		{"init", repository},
		{"-C", repository, "add", "fixture.txt"},
		{"-C", repository, "-c", "user.name=Paperboat", "-c", "user.email=paperboat@example.invalid", "commit", "-m", "qualification"},
	} {
		if output, err := exec.Command(git, args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare the Git fixture (git %s): %v: %s", args[0], err, output)
		}
	}
}

// publishProtectedS4UServiceBinary puts a copy of the test binary where the installed service binary lives: a folder with the
// installer's access list (statedir.WindowsBinaryDACL: SYSTEM and Administrators full control, local users read and run) and
// refuses to go on unless statedir's own admin-only check accepts it.
func publishProtectedS4UServiceBinary(t *testing.T, source, directory string) string {
	t.Helper()
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString(statedir.WindowsBinaryDACL)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatalf("protect the service binary folder: %v", err)
	}
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(directory, "paperboat-service.exe")
	if err := os.WriteFile(binary, body, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{directory, binary} {
		if err := statedir.CheckAdminOnly(path); err != nil {
			t.Fatalf("the published service binary is not admin-only: %v", err)
		}
	}
	return binary
}

// runS4UChildChecks is what the logged-out child does as the owner; each check's failure text is "" when it passed.
func runS4UChildChecks(fixtures, networkAddress, protectedBinary string) (descendant uint32, checks map[string]string) {
	checks = map[string]string{}
	record := func(name string, err error) {
		checks[name] = ""
		if err != nil {
			checks[name] = err.Error()
		}
	}
	record("dpapi", s4uReadDPAPI(s4uDPAPIRef(fixtures, false), s4uDPAPIValue))
	record("dpapi_second", s4uReadDPAPI(s4uDPAPIRef(fixtures, true), s4uSecondDPAPIValue))
	record("file_secret_store", s4uFileSecretRoundTrip(filepath.Join(fixtures, "file-secrets")))
	record("efs", s4uReadEFS(filepath.Join(fixtures, "efs.txt")))
	record("git", s4uRunGit(filepath.Join(fixtures, "repository")))
	record("network", s4uDial(networkAddress))
	record("proxy_setting", s4uProxySetting(filepath.Join(fixtures, "file-secrets", "proxy")))
	record("service_binary_protected", s4uCannotMutate(protectedBinary))
	executable, err := os.Executable()
	if err != nil {
		checks["job_descendant"] = err.Error()
		return 0, checks
	}
	command := exec.Command(executable, "-test.run=^TestNativeS4ULaunchWithoutOwnerSession$", "-test.count=1")
	command.Env = append(os.Environ(), s4uChildEnvironment+"="+s4uDescendantMarker)
	if err := command.Start(); err != nil {
		checks["job_descendant"] = err.Error()
		return 0, checks
	}
	checks["job_descendant"] = ""
	return uint32(command.Process.Pid), checks
}

func s4uReadDPAPI(ref, want string) error {
	got, err := config.KeyringStore{}.Get(ref)
	if err != nil {
		return fmt.Errorf("read the owner's credential: %w", err)
	}
	if got != want {
		return errors.New("the credential value did not match")
	}
	return nil
}

// s4uFileSecretRoundTrip creates a fresh FileSecretStore value and reads it back through a second store on the same directory.
func s4uFileSecretRoundTrip(directory string) error {
	const ref = "runtime-transfer-key"
	if err := (config.FileSecretStore{Dir: directory}).Set(ref, s4uFileSecretValue); err != nil {
		return fmt.Errorf("create: %w", err)
	}
	reopened := config.FileSecretStore{Dir: directory}
	got, err := reopened.Get(ref)
	if err != nil {
		return fmt.Errorf("reopen: %w", err)
	}
	if got != s4uFileSecretValue {
		return errors.New("the reopened value did not match")
	}
	return reopened.Delete(ref)
}

// s4uProxySetting makes and undoes the owner's own browser proxy setting while nobody is signed in: hostd started at
// boot does this before the owner signs in.
func s4uProxySetting(state string) error {
	if err := os.MkdirAll(filepath.Join(state, "private-access"), 0o700); err != nil {
		return err
	}
	manager, err := privateproxyconfig.NewPlatformManager(state)
	if err != nil {
		return err
	}
	pac := "http://127.0.0.1:17392/proxy-" + strings.Repeat("a", 64) + ".pac"
	if err := manager.Install(context.Background(), pac); err != nil {
		return fmt.Errorf("install: %w (%v)", err, errors.Unwrap(err))
	}
	browser, err := privateproxyconfig.BrowserProxy(context.Background())
	if err := privateproxyconfig.Restore(context.Background(), state); err != nil {
		return fmt.Errorf("restore: %w (%v)", err, errors.Unwrap(err))
	}
	after, afterErr := privateproxyconfig.BrowserProxy(context.Background())
	if err != nil || afterErr != nil || browser != privateproxyconfig.BrowserPaperboat || after != privateproxyconfig.BrowserUnset {
		return fmt.Errorf("setting %q then %q (%v, %v)", browser, after, err, afterErr)
	}
	return nil
}

func s4uEncrypted(path string) bool {
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	return err == nil && attributes&windows.FILE_ATTRIBUTE_ENCRYPTED != 0
}

// s4uReadEFS reads the file the owner encrypted: the logged-out child must be able to use the owner's EFS key.
func s4uReadEFS(path string) error {
	if !s4uEncrypted(path) {
		return errors.New("the fixture is not encrypted")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the encrypted file: %w", err)
	}
	if string(body) != s4uEFSValue {
		return errors.New("the decrypted value did not match")
	}
	return nil
}

func s4uRunGit(repository string) error {
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	output, err := exec.Command(git, "-C", repository, "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(output))) != 40 {
		return errors.New("malformed commit identifier")
	}
	return nil
}

func s4uDial(address string) error {
	connection, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		return err
	}
	return connection.Close()
}

// s4uCannotMutate: the owner may read the service binary (so a refusal below is the access list, not a missing path) but cannot
// truncate, replace, rename or delete it, nor create a sibling or a folder beside it.
func s4uCannotMutate(binary string) error {
	if _, err := os.ReadFile(binary); err != nil {
		return fmt.Errorf("the owner cannot read the service binary: %w", err)
	}
	if handle, err := os.OpenFile(binary, os.O_WRONLY|os.O_TRUNC, 0); err == nil {
		_ = handle.Close()
		return errors.New("the owner truncated the service binary")
	}
	sibling := binary + ".owner-copy"
	if err := os.WriteFile(sibling, []byte("x"), 0o600); err == nil {
		_ = os.Remove(sibling)
		return errors.New("the owner created a file beside the service binary")
	}
	folder := filepath.Join(filepath.Dir(binary), "owner-folder")
	if err := os.Mkdir(folder, 0o700); err == nil {
		_ = os.Remove(folder)
		return errors.New("the owner created a folder beside the service binary")
	}
	if err := os.Rename(binary, binary+".owner-moved"); err == nil {
		return errors.New("the owner renamed the service binary")
	}
	if err := os.Remove(binary); err == nil {
		return errors.New("the owner deleted the service binary")
	}
	if _, err := os.Stat(binary); err != nil {
		return fmt.Errorf("the service binary is gone: %w", err)
	}
	return nil
}

// s4uProcessRunning reports whether pid is a live process (the job's descendant: the owner's process, opened by LocalSystem).
func s4uProcessRunning(pid uint32) bool {
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(process)
	result, err := windows.WaitForSingleObject(process, 0)
	return err == nil && result == uint32(windows.WAIT_TIMEOUT)
}

func waitS4UProcessExit(pid uint32, timeout time.Duration) error {
	for deadline := time.Now().Add(timeout); s4uProcessRunning(pid); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d is still running after %s", pid, timeout)
		}
	}
	return nil
}
