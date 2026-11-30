package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func stubForegroundSSHD(t *testing.T, listening bool, installed bool, osRelease string) *[]string {
	t.Helper()
	oldListening, oldLook, oldRun, oldRelease := foregroundSSHListening, foregroundLookSSHD, foregroundRun, foregroundOSRelease
	t.Cleanup(func() {
		foregroundSSHListening, foregroundLookSSHD, foregroundRun, foregroundOSRelease = oldListening, oldLook, oldRun, oldRelease
	})
	var ran []string
	foregroundSSHListening = func() bool { return listening }
	foregroundLookSSHD = func() (string, error) {
		if installed {
			return "/usr/sbin/sshd", nil
		}
		return "", errors.New("sshd is not installed")
	}
	foregroundRun = func(_ context.Context, environment []string, name string, args ...string) error {
		ran = append(ran, strings.TrimSpace(strings.Join(environment, " ")+" "+name+" "+strings.Join(args, " ")))
		if name == "apk" || name == "apt-get" && len(args) > 0 && args[0] == "install" {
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
	sshd, err := prepareForegroundSSHD(context.Background(), &bytes.Buffer{})
	if err != nil || sshd != "/usr/sbin/sshd" {
		t.Fatalf("prepareForegroundSSHD = %q, %v", sshd, err)
	}
	want := []string{"apk add --no-cache openssh-server openssh-keygen", "ssh-keygen -A"}
	if !reflect.DeepEqual(*ran, want) {
		t.Fatalf("ran %q; want %q", *ran, want)
	}
}

func TestSSHServerInstallCommandsAreNonInteractive(t *testing.T) {
	commands, environment, err := sshServerInstallCommands(osReleaseIDsFrom(t, "ID=ubuntu\nID_LIKE=debian\n"))
	if err != nil || len(commands) != 2 || !reflect.DeepEqual(environment, []string{"DEBIAN_FRONTEND=noninteractive"}) ||
		!strings.Contains(strings.Join(commands[1], " "), "install -y") {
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
	if sshd, err := prepareForegroundSSHD(context.Background(), &bytes.Buffer{}); err != nil || sshd != "" || len(*ran) != 0 {
		t.Fatalf("listening sshd: %q, %v, ran %q", sshd, err, *ran)
	}
	ran = stubForegroundSSHD(t, false, false, "ID=debian\n")
	t.Setenv("PAPERBOAT_SSHD", "off")
	if sshd, err := prepareForegroundSSHD(context.Background(), &bytes.Buffer{}); err != nil || sshd != "" || len(*ran) != 0 {
		t.Fatalf("PAPERBOAT_SSHD=off: %q, %v, ran %q", sshd, err, *ran)
	}
}

// Without a supported package manager the machine still starts; only pb ssh is unavailable, and it says why.
func TestStartForegroundSSHDFailureIsReportedNotFatal(t *testing.T) {
	stubForegroundSSHD(t, false, false, "ID=plan9\n")
	var stderr bytes.Buffer
	startForegroundSSHD(context.Background(), &stderr)
	if !strings.Contains(stderr.String(), "pb ssh will not reach this container") || !strings.Contains(stderr.String(), "openssh-server") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
