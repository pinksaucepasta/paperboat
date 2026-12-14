//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// systemCommandDirectory is where the machine's one pb command lives (on every PATH). A variable so tests can use a
// temporary directory.
var systemCommandDirectory = "/usr/local/bin"

// userCommandPath is the pb a user-mode pb install puts in the account's own ~/.local/bin ("" without a home).
func userCommandPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "bin", "pb")
}

// installBinaryOnly is pb install on a machine without systemd: it puts the binary in place and changes nothing
// else, then tells the user how to run it. The one pb of the machine is systemCommandDirectory/pb; only root writes
// that directory, so another account is asked for administrator approval.
func installBinaryOnly(ctx context.Context, executable string, stderr io.Writer) (string, error) {
	directory := systemCommandDirectory
	if usermode.Enabled() {
		// User mode runs Paperboat as this account alone, so its pb is the account's own: no administrator approval.
		path := userCommandPath()
		if path == "" {
			return "", errors.New("finding this account's home directory for pb failed: HOME is not set")
		}
		directory = filepath.Dir(path)
	}
	target := filepath.Join(directory, "pb")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return "", fmt.Errorf("creating the install directory failed: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(executable); err != nil || resolved != target {
		err := copyExecutable(executable, target)
		if errors.Is(err, os.ErrPermission) && os.Geteuid() != 0 {
			command := privilegedInstallCommand(ctx, os.Geteuid(), "", strconv.Itoa(os.Getuid()), "/usr/bin/install", "-m", "0755", executable, target)
			command.Stdin, command.Stdout, command.Stderr = os.Stdin, stderr, stderr
			err = command.Run()
		}
		if err != nil {
			return "", systemCommandRefusal(target, err)
		}
	}
	// pb pair (with a token) and pb login start pb daemon --foreground themselves on a machine without systemd.
	fmt.Fprintf(stderr, "Installed pb at %s. This machine has no systemd: pb login, or pb pair with a token, starts Paperboat here.\n", target)
	if !strings.Contains(":"+os.Getenv("PATH")+":", ":"+directory+":") {
		fmt.Fprintf(stderr, "%s is not on your PATH: add it to run pb by name.\n", directory)
	}
	return target, nil
}

// systemCommandRefusal says plainly what to do when this account cannot put pb in the system command directory (and
// has no working sudo): it is a sentence the CLI prints as it is, not a masked failure.
func systemCommandRefusal(target string, cause error) error {
	return &adminclient.Refusal{
		Message: fmt.Sprintf("pb install cannot copy pb to %s: this account cannot write there and sudo did not do it. "+
			"Run pb install as root, or skip it and run Paperboat as your own account: pb login, pb pair with a token, or pb daemon start.", target),
		Cause: errors.Join(ErrSystemCommandNotWritable, cause),
	}
}

// copyExecutable replaces target atomically, so a running pb at target is never half written.
func copyExecutable(source, target string) (resultErr error) {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	//paperboat:allow-source-policy atomic-replacement owner=hostruntime-install reason=streamed-binary-activation
	out, err := os.CreateTemp(filepath.Dir(target), ".pb-install-*")
	if err != nil {
		return err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, os.Remove(out.Name()))
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}
	if err := errors.Join(out.Chmod(0o755), out.Sync(), out.Close()); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=hostruntime-install reason=streamed-binary-activation
	return os.Rename(out.Name(), target)
}
