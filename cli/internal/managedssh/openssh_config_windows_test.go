//go:build windows

package managedssh

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWindowsOpenSSHOptionConflictOmitsConfiguredCommandValues(t *testing.T) {
	err := &OpenSSHOptionConflict{Line: 12, Option: "KnownHostsCommand", Existing: `C:\private-user\pb.exe --token secret`, Required: `C:\Program Files\Paperboat\pb.exe --known-hosts`}
	if !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("conflict sentinel lost: %v", err)
	}
	for _, private := range []string{"private-user", "secret", "known-hosts"} {
		if strings.Contains(err.Error(), private) {
			t.Fatalf("conflict error exposed configured value %q: %q", private, err)
		}
	}
	var classified interface {
		DiagnosticStage() string
		DiagnosticCode() string
	}
	if !errors.As(err, &classified) || classified.DiagnosticStage() != "command" || classified.DiagnosticCode() != "managed_ssh_failed" {
		t.Fatalf("conflict classification missing: %#v", err)
	}
}

func TestValidateInstalledOpenSSHConfigAcceptsTargetBlocks(t *testing.T) {
	home := managedSSHWindowsTestHome(t)
	agentSocket := `\\.\pipe\paperboat-ssh-agent-test`
	config := OpenSSHConfig{Endings: testEndings,
		Home:                 home,
		ProxyCommand:         `"C:\Program Files\Paperboat\bin\pb.exe" __ssh-proxy --host %h --port %p --user %r`,
		KnownHostsCommand:    `"C:\Program Files\Paperboat\bin\pb.exe" __ssh-known-hosts --host %h --port %p`,
		LANKnownHostsCommand: `"C:\Program Files\Paperboat\bin\pb.exe" __ssh-known-hosts --host %h --port %p --key %K`,
		AgentSocket:          agentSocket,
		IdentityFile:         ManagedIdentityPublicKeyPath(home),
		CertificateCommand:   "//?/C:/PROGRA~1/PAPERB~1/bin/pb.exe",
		Targets: []OpenSSHAliasTarget{
			{Alias: "hn", User: "root", Port: 22},
			{Alias: "win-target", User: "Tester", Port: 38222},
		},
	}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, 0, agentSocket, testEndings); err != nil {
		t.Fatalf("target-bearing installed config was rejected: %v", err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, 0, `\\.\pipe\paperboat-ssh-agent-other`, testEndings); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("mismatched agent socket error=%v", err)
	}
}

func TestOpenSSHConfigHoldsAThousandWindowsMachines(t *testing.T) {
	home := managedSSHWindowsTestHome(t)
	config := OpenSSHConfig{Endings: testEndings, Home: home,
		ProxyCommand:         `"C:\Program Files\Paperboat\bin\pb.exe" __ssh-proxy --host %h --port %p --user %r`,
		KnownHostsCommand:    `"C:\Program Files\Paperboat\bin\pb.exe" __ssh-known-hosts --host %h --port %p`,
		LANKnownHostsCommand: `"C:\Program Files\Paperboat\bin\pb.exe" __ssh-known-hosts --host %h --port %p --key %K`,
		AgentSocket:          `\\.\pipe\paperboat-ssh-agent-test`, IdentityFile: ManagedIdentityPublicKeyPath(home),
		CertificateCommand: "//?/C:/PROGRA~1/PAPERB~1/bin/pb.exe", Targets: thousandWindowsMachines()}
	for _, changed := range []bool{true, false} {
		if result, err := InstallOpenSSHConfig(config); err != nil || result.Changed != changed {
			t.Fatalf("install: %+v, %v", result, err)
		}
	}
	if err := ValidateInstalledOpenSSHConfig(home, 0, config.AgentSocket, testEndings); err != nil {
		t.Fatal(err)
	}
}

func TestUninstallOpenSSHConfigIgnoresUnmanagedSSHDirectory(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(directory, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("example.invalid ssh-ed25519 AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := UninstallOpenSSHConfig(home, 0)
	if err != nil || result.Changed {
		t.Fatalf("uninstall unmanaged directory: result=%+v error=%v", result, err)
	}
	if _, err := os.Stat(knownHosts); err != nil {
		t.Fatalf("unmanaged known_hosts changed: %v", err)
	}
}

func TestUninstallManagedIdentityIgnoresUnmanagedSSHDirectory(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(directory, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("example.invalid ssh-ed25519 AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UninstallManagedIdentityPublicKey(home, 0); err != nil {
		t.Fatalf("uninstall absent managed identity: %v", err)
	}
	if _, err := os.Stat(knownHosts); err != nil {
		t.Fatalf("unmanaged known_hosts changed: %v", err)
	}
}

func TestUninstallOpenSSHConfigDoesNotIgnorePartialManagedState(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "config"), []byte("Host *\n# "+openSSHIncludeMarker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallOpenSSHConfig(home, 0); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("partial managed state error=%v", err)
	}
}

// A user moved pb's Include line under a Host block: OpenSSH then applies it to that host only.
func TestWindowsOpenSSHConfigMovedIncludeIsRepaired(t *testing.T) {
	const line = "Include ~/.ssh/paperboat_config # paperboat-managed-ssh-include-v1\n"
	for _, test := range []struct{ name, moved, repaired, removed string }{
		{"nested", "# top\nHost x\n  User a\n  " + line + "  Port 2\n", "# top\n" + line + "Host x\n  User a\n  Port 2\n", "# top\nHost x\n  User a\n  Port 2\n"},
		{"equals", "Host=x\n" + line, line + "Host=x\n", "Host=x\n"},
		{"commented", "# top\n# " + line + "Host x\n", "# top\n# " + line + "Host x\n", "# top\nHost x\n"},
	} {
		for _, repair := range []bool{true, false} {
			home, config := managedSSHWindowsTestHome(t), OpenSSHConfig{}
			config = managedSSHWindowsTestConfig(home)
			path := filepath.Join(home, ".ssh", "config")
			read := func() string { value, _ := os.ReadFile(path); return string(value) }
			write := func(value string) {
				if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := InstallOpenSSHConfig(config); err != nil {
				t.Fatal(err)
			}
			write(test.moved)
			if err := ValidateInstalledOpenSSHConfig(home, config.OwnerUID, config.AgentSocket, config.Endings); !errors.Is(err, ErrOpenSSHConfigConflict) {
				t.Fatalf("%s: validate=%v", test.name, err)
			}
			if repair {
				if _, err := InstallOpenSSHConfig(config); err != nil || read() != test.repaired {
					t.Fatalf("%s: repair=%v config=%q", test.name, err, read())
				}
			}
			if _, err := UninstallOpenSSHConfig(home, config.OwnerUID); err != nil || read() != test.removed {
				t.Fatalf("%s: uninstall=%v config=%q", test.name, err, read())
			}
		}
	}
}

// Windows' own ssh.exe sends every ending of a machine and of a published LAN host to pb, beside the user's own entry for
// one of the endings; one the user routes themselves stays theirs.
func TestWindowsOpenSSHConfigAnswersEveryEnding(t *testing.T) {
	home := managedSSHWindowsTestHome(t)
	config := managedSSHWindowsTestConfig(home)
	config.Endings, config.CertificateCommand = threeEndings, "exit 0 &"
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".ssh", "config")
	main, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	main = append(main, "Host *.exampleboat\r\n  ServerAliveInterval 37\r\n"...)
	if err := os.WriteFile(path, main, 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := InstallOpenSSHConfig(config); err != nil || result.Changed || len(result.Endings.All()) != 3 {
		t.Fatalf("beside the user's entry: %+v %v", result, err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, 0, config.AgentSocket, threeEndings); err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(home, "config")
	// ssh finds ~ from the account, not this test's home, and Git's ssh skips an Include with a drive path: the fragment
	// stands where its Include line, the file's first, was.
	fragment, err := os.ReadFile(filepath.Join(home, ".ssh", "paperboat_config"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(main), openSSHIncludeMarker+"\n")
	if !found {
		t.Fatalf("no Include line: %q", main)
	}
	if err := os.WriteFile(absolute, []byte(string(fragment)+rest), 0o600); err != nil {
		t.Fatal(err)
	}
	// The built-in OpenSSH and Git's, whichever this computer has.
	var executables []string
	for _, name := range []string{filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "ssh.exe"), "ssh.exe"} {
		if path, err := exec.LookPath(name); err == nil && !slices.Contains(executables, path) {
			executables = append(executables, path)
		}
	}
	if len(executables) == 0 {
		t.Skip("no OpenSSH client")
	}
	for _, executable := range executables {
		for _, name := range []string{"hn", "nas.hn", "192.168.1.50.hn"} {
			for _, host := range threeEndings.Hosts(name) {
				output, err := exec.CommandContext(t.Context(), executable, "-F", absolute, "-G", "root@"+host).CombinedOutput()
				if err != nil {
					t.Fatalf("ssh -G %s: %v\n%s", host, err, output)
				}
				text := string(output)
				if !strings.Contains(text, "__ssh-proxy --host %h") || strings.Contains(text, "--key %K") != (name != "hn") ||
					strings.HasSuffix(host, ".exampleboat") != strings.Contains(text, "serveraliveinterval 37") {
					t.Errorf("%s %s:\n%s", executable, host, text)
				}
			}
		}
	}
	if err := os.WriteFile(path, append(main, "  ProxyJump bastion\r\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := InstallOpenSSHConfig(config); err != nil || !result.Changed || len(result.Endings.All()) != 2 {
		t.Fatalf("own ending: %+v %v", result, err)
	}
}
