package windowsopenssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// verifyInstalledResult must verify every installed binary, not just the first:
// a missing non-first binary (sftp-server.exe) is an untrusted install and yields
// no result at all.
func TestCovWinSSHVerifyInstalledResultChecksEveryBinary(t *testing.T) {
	binaries := []string{"ssh.exe", "sshd.exe", "scp.exe", "sftp.exe", "sftp-server.exe", "ssh-keygen.exe"}
	for _, test := range []struct {
		name      string
		omit      string
		wantCalls int
		wantErr   bool
	}{
		{"all present", "", 6, false},
		{"missing ssh.exe", "ssh.exe", 0, true},
		{"missing sftp-server.exe", "sftp-server.exe", 4, true},
		{"missing ssh-keygen.exe", "ssh-keygen.exe", 5, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			install := filepath.Join(root, "OpenSSH")
			state := filepath.Join(root, "state")
			if err := os.MkdirAll(install, 0o700); err != nil {
				t.Fatal(err)
			}
			paths := make([]string, len(binaries))
			for i, name := range binaries {
				paths[i] = filepath.Join(install, name)
				if name == test.omit {
					continue
				}
				if err := os.WriteFile(paths[i], []byte("pe"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runner := &fakeRunner{}
			config := Config{
				Platform: "windows", InstallRoot: install, StateRoot: state,
				ApprovedVersion: ApprovedVersion, ExpectedPublisher: "Microsoft", Port: 38222, Runner: runner,
			}
			got, err := verifyInstalledResult(context.Background(), config)
			if len(runner.calls) != test.wantCalls {
				t.Fatalf("verify calls = %d, want %d (%#v)", len(runner.calls), test.wantCalls, runner.calls)
			}
			for i := 0; i < test.wantCalls; i++ {
				script := runner.calls[i].args[len(runner.calls[i].args)-1]
				if !strings.Contains(script, paths[i]) {
					t.Fatalf("call %d script does not name %s: %s", i, paths[i], script)
				}
			}
			if test.wantErr {
				if !errors.Is(err, ErrUntrustedBinary) {
					t.Fatalf("error = %v, want ErrUntrustedBinary for missing %s", err, test.omit)
				}
				if got != (Result{}) {
					t.Fatalf("result = %#v, want zero on failure", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := Result{
				PackageID: PackageID, Version: ApprovedVersion,
				SSHPath: paths[0], SSHDPath: paths[1], SCPPath: paths[2],
				SFTPClientPath: paths[3], SFTPPath: paths[4], KeygenPath: paths[5],
				ConfigPath: filepath.Join(state, "sshd_config"), Port: 38222,
			}
			if got != want {
				t.Fatalf("result = %#v, want %#v", got, want)
			}
		})
	}
}
