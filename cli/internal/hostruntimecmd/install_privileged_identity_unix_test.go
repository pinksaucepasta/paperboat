//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"os"
	"reflect"
	"testing"
)

func TestPrivilegedInstallCommandsSelectRootHomeAndKeepEnrolledUID(t *testing.T) {
	// The plain child (no systemd-run, or macOS); the transient-service form is TestInstallStepsRunAsATransientServiceOnLinux.
	t.Setenv("SUDO_UID", "")
	previous := systemdRun
	t.Cleanup(func() { systemdRun = previous })
	systemdRun = "/nonexistent/systemd-run"
	for _, operation := range []string{"install-supplied", "commit-supplied", "rollback-supplied", "manuals"} {
		t.Run(operation, func(t *testing.T) {
			arguments := []string{"__runtime-service", operation}
			if operation == "manuals" {
				arguments = []string{"--no-customization", "__man-pages", "--directory", "/usr/local/share/man"}
			}
			for _, uid := range []int{501, 0} {
				command := privilegedInstallCommand(context.Background(), uid, "/var/root", "501", "/protected/pb", arguments...)
				want := []string{"/usr/bin/sudo", "-H", "--", "/usr/bin/env", "PAPERBOAT_INVOKING_UID=501", "/protected/pb"}
				if uid == 0 {
					want = []string{"/usr/bin/env", "HOME=/var/root", "USER=root", "LOGNAME=root", "PAPERBOAT_INVOKING_UID=501", "/protected/pb"}
				}
				want = append(want, arguments...)
				if !reflect.DeepEqual(command.Args, want) {
					t.Fatalf("effective UID %d: args=%q want=%q", uid, command.Args, want)
				}
			}
		})
	}
}

func TestPrivilegedInstallDirectRootChildOverridesInheritedUserHome(t *testing.T) {
	t.Setenv("HOME", "/enrolled-home")
	t.Setenv("USER", "enrolled")
	t.Setenv("LOGNAME", "enrolled")
	command := privilegedInstallCommand(t.Context(), 0, "/var/root", "501", "/bin/sh", "-c", `printf '%s\n' "$HOME" "$USER" "$LOGNAME" "$PAPERBOAT_INVOKING_UID"`)
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(output) != "/var/root\nroot\nroot\n501\n" {
		t.Fatalf("unexpected child identity: %q", output)
	}
	if os.Getenv("HOME") != "/enrolled-home" || os.Getenv("USER") != "enrolled" || os.Getenv("LOGNAME") != "enrolled" {
		t.Fatal("privileged child changed parent identity")
	}
}

// F26: during a recipe install (PB_RECIPE set) pb install never asks for a sudo password.
func TestPrivilegedInstallUsesNonInteractiveSudoForARecipe(t *testing.T) {
	t.Setenv("PB_RECIPE", "pbr_x")
	command := privilegedInstallCommand(context.Background(), 501, "/var/root", "501", "/protected/pb", "__runtime-service", "install-supplied")
	if len(command.Args) < 3 || command.Args[0] != "/usr/bin/sudo" || command.Args[1] != "-n" {
		t.Fatalf("args = %q", command.Args)
	}
}

// `sudo ./pb install` on a file the sudo user owns: the root step (a transient service with a clean environment)
// must still learn who ran sudo, or it refuses the file as "owned by another user".
func TestPrivilegedInstallCommandCarriesSudoUserOnlyAsRoot(t *testing.T) {
	previous := systemdRun
	t.Cleanup(func() { systemdRun = previous })
	systemdRun = "/nonexistent/systemd-run"
	t.Setenv("SUDO_UID", "1001")
	root := privilegedInstallCommand(context.Background(), 0, "/root", "0", "/protected/pb", "__runtime-service", "install-supplied")
	want := []string{"/usr/bin/env", "HOME=/root", "USER=root", "LOGNAME=root", "PAPERBOAT_INVOKING_UID=0", "SUDO_UID=1001", "/protected/pb", "__runtime-service", "install-supplied"}
	if !reflect.DeepEqual(root.Args, want) {
		t.Fatalf("args=%q want=%q", root.Args, want)
	}
	user := privilegedInstallCommand(context.Background(), 1001, "", "1001", "/protected/pb", "__runtime-service", "install-supplied")
	for _, argument := range user.Args {
		if argument == "SUDO_UID=1001" {
			t.Fatalf("non-root caller forwarded SUDO_UID: %q", user.Args)
		}
	}
	t.Setenv("SUDO_UID", "x")
	for _, argument := range privilegedInstallCommand(context.Background(), 0, "/root", "0", "/protected/pb").Args {
		if len(argument) > 9 && argument[:9] == "SUDO_UID=" {
			t.Fatalf("malformed SUDO_UID forwarded: %q", argument)
		}
	}
}
