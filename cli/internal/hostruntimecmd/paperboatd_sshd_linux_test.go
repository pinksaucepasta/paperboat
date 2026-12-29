package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

func stubForegroundSSHD(t *testing.T, listening bool, installed bool, osRelease string) *[]string {
	t.Helper()
	oldListening, oldLook, oldRun, oldRelease, oldSudo := foregroundSSHListening, foregroundLookSSHD, foregroundRun, foregroundOSRelease, foregroundSudoWorks
	t.Cleanup(func() {
		foregroundSSHListening, foregroundLookSSHD, foregroundRun, foregroundOSRelease, foregroundSudoWorks = oldListening, oldLook, oldRun, oldRelease, oldSudo
	})
	foregroundSudoWorks = func(context.Context) bool { return false }
	var ran []string
	foregroundSSHListening = func(uint16) bool { return listening }
	foregroundLookSSHD = func() (string, error) {
		if installed {
			return "/usr/sbin/sshd", nil
		}
		return "", errors.New("sshd is not installed")
	}
	foregroundRun = func(_ context.Context, environment []string, name string, args ...string) error {
		ran = append(ran, strings.TrimSpace(strings.Join(environment, " ")+" "+name+" "+strings.Join(args, " ")))
		if name == "sudo" && len(args) > 1 {
			name, args = args[1], args[2:]
		}
		if name == "apk" || name == "apt-get" && len(args) > 0 && slices.Contains(args, "install") {
			installed = true
		}
		return nil
	}
	foregroundOSRelease = filepath.Join(t.TempDir(), "os-release")
	if err := os.WriteFile(foregroundOSRelease, []byte(osRelease), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_SSHD", "")
	return &ran
}

func TestForegroundSSHDInstallsOpenSSHNonInteractivelyWhenMissing(t *testing.T) {
	if os.Geteuid() != 0 {
		// prepareForegroundSSHD creates /run/sshd; only the plan and commands are checked without root.
		t.Skip("creates /run/sshd")
	}
	ran := stubForegroundSSHD(t, false, false, "ID=alpine\n")
	argv, err := prepareForegroundSSHD(context.Background(), sshdTarget{port: 22, privilege: true}, &bytes.Buffer{})
	if err != nil || !reflect.DeepEqual(argv, []string{"/usr/sbin/sshd", "-D", "-e", "-o", "UsePAM=no"}) {
		t.Fatalf("prepareForegroundSSHD = %q, %v", argv, err)
	}
	want := []string{"apk add --no-cache openssh-server openssh-keygen", "ssh-keygen -A"}
	if !reflect.DeepEqual(*ran, want) {
		t.Fatalf("ran %q; want %q", *ran, want)
	}
}

func TestSSHServerInstallCommandsAreNonInteractive(t *testing.T) {
	commands, environment, err := sshServerInstallCommands(osReleaseIDsFrom(t, "ID=ubuntu\nID_LIKE=debian\n"))
	if err != nil || len(commands) != 2 || !reflect.DeepEqual(environment, []string{"DEBIAN_FRONTEND=noninteractive"}) ||
		!strings.Contains(strings.Join(commands[1], " "), "DPkg::Lock::Timeout=120 install -y") {
		t.Fatalf("ubuntu plan = %q, %q, %v", commands, environment, err)
	}
	if commands, _, err := sshServerInstallCommands(osReleaseIDsFrom(t, "ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n")); err != nil || commands[0][0] != "dnf" || commands[0][2] != "-y" {
		t.Fatalf("rocky plan = %q, %v", commands, err)
	}
	if _, _, err := sshServerInstallCommands(osReleaseIDsFrom(t, "ID=plan9\n")); err == nil {
		t.Fatal("unknown distribution got an install plan")
	}
}

func osReleaseIDsFrom(t *testing.T, body string) []string {
	path := filepath.Join(t.TempDir(), "os-release")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return osReleaseIDs(path)
}

// An image that already runs sshd, or PAPERBOAT_SSHD=off, is left alone: nothing installed, nothing started.
func TestForegroundSSHDLeavesARunningOrDisabledSSHDAlone(t *testing.T) {
	ran := stubForegroundSSHD(t, true, false, "ID=debian\n")
	if argv, err := prepareForegroundSSHD(context.Background(), sshdTarget{port: 22, privilege: true}, &bytes.Buffer{}); err != nil || argv != nil || len(*ran) != 0 {
		t.Fatalf("listening sshd: %q, %v, ran %q", argv, err, *ran)
	}
	ran = stubForegroundSSHD(t, false, false, "ID=debian\n")
	t.Setenv("PAPERBOAT_SSHD", "off")
	if argv, err := prepareForegroundSSHD(context.Background(), sshdTarget{port: 22, privilege: true}, &bytes.Buffer{}); err != nil || argv != nil || len(*ran) != 0 {
		t.Fatalf("PAPERBOAT_SSHD=off: %q, %v, ran %q", argv, err, *ran)
	}
}

// Without a supported package manager the machine still starts; only pb ssh is unavailable, and it says why.
func TestStartForegroundSSHDFailureIsReportedNotFatal(t *testing.T) {
	stubForegroundSSHD(t, false, false, "ID=plan9\n")
	var stderr bytes.Buffer
	startForegroundSSHD(context.Background(), sshdTarget{port: 22, privilege: true}, &stderr)
	if !strings.Contains(stderr.String(), "pb ssh will not reach this container") || !strings.Contains(stderr.String(), "openssh-server") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// The same path in user mode: its own sshd on the loopback user port with a key and config under its state, and
// without root or sudo it installs nothing and prints the exact command.
func TestForegroundSSHDUserModeSharesThePath(t *testing.T) {
	ran := stubForegroundSSHD(t, false, true, "ID=debian\n")
	target := sshdTarget{port: 22022, keyDir: filepath.Join(t.TempDir(), "sshd")}
	argv, err := prepareForegroundSSHD(context.Background(), target, &bytes.Buffer{})
	config := filepath.Join(target.keyDir, "sshd_config")
	if err != nil || !reflect.DeepEqual(argv, []string{"/usr/sbin/sshd", "-D", "-e", "-f", config}) {
		t.Fatalf("user-mode argv = %q, %v", argv, err)
	}
	body, err := os.ReadFile(config)
	if err != nil || !strings.Contains(string(body), "Port 22022\n") || !strings.Contains(string(body), "ListenAddress 127.0.0.1\n") ||
		!strings.Contains(string(body), "UsePAM no\n") || !strings.Contains(string(body), "Subsystem sftp internal-sftp\n") {
		t.Fatalf("user sshd_config = %q, %v", body, err)
	}
	if len(*ran) != 1 || !strings.HasPrefix((*ran)[0], "ssh-keygen -q -t ed25519") {
		t.Fatalf("ran %q; want only the user host key generation", *ran)
	}

	stubForegroundSSHD(t, false, false, "ID=debian\n")
	if _, err := prepareForegroundSSHD(context.Background(), target, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=120 install -y") {
		t.Fatalf("user without sudo: %v; want the exact install command", err)
	}
}

func TestForegroundSSHDTargetByMode(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	saved := sshdEUID
	t.Cleanup(func() { sshdEUID = saved })
	sshdEUID = func() int { return 0 }
	if target := foregroundSSHDTarget(); target != (sshdTarget{port: 22, privilege: true}) {
		t.Fatalf("root target = %+v", target)
	}
	sshdEUID = func() int { return 1000 }
	if target := foregroundSSHDTarget(); target.port != 22022 || target.privilege || target.keyDir != filepath.Join(statedir.UserDir(), "sshd") {
		t.Fatalf("user target = %+v", target)
	}
}

// Root's container tools come from the system directories only, and never see the enrollment credential.
func TestContainerToolsIgnorePATHAndTheCredential(t *testing.T) {
	planted := t.TempDir()
	if err := os.WriteFile(filepath.Join(planted, "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", planted)
	if path, err := systemCommand("sh"); err != nil || filepath.Dir(path) == planted {
		t.Fatalf("sh resolved to %q, %v", path, err)
	}
	kept := withoutEnrollment([]string{"A=1", "PAPERBOAT_ENROLLMENT_CREDENTIAL=pbe_x", "B=2"})
	if strings.Join(kept, ",") != "A=1,B=2" {
		t.Fatalf("environment = %q", kept)
	}
}
