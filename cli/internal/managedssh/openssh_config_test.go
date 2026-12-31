//go:build darwin || linux

package managedssh

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenSSHConfigInstallRepairAndExactUninstall(t *testing.T) {
	home := openSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	original := []byte("# personal header\n\nHost *\n    ServerAliveInterval 30\n")
	if err := os.WriteFile(filepath.Join(directory, "config"), original, 0o600); err != nil {
		t.Fatal(err)
	}
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "box", User: "pbt", Port: 22}}
	installed, err := InstallOpenSSHConfig(config)
	if err != nil || !installed.Changed {
		t.Fatalf("installed=%+v error=%v", installed, err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, uint32(os.Getuid()), config.AgentSocket, config.Endings); err != nil {
		t.Fatalf("validate daemon-installed config: %v", err)
	}
	alternate := config
	alternate.AgentSocket = filepath.Join(home, ".paperboat", "run", "other-agent.sock")
	if err := ValidateInstalledOpenSSHConfig(home, uint32(os.Getuid()), alternate.AgentSocket, config.Endings); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("mismatched-agent validation error=%v", err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, uint32(os.Getuid()), config.AgentSocket, config.Endings); err != nil {
		t.Fatalf("path-independent validation error=%v", err)
	}
	main := readOpenSSHTestFile(t, filepath.Join(directory, "config"))
	includeOffset := strings.Index(string(main), openSSHIncludeMarker)
	hostOffset := strings.Index(string(main), "Host *")
	if includeOffset < 0 || hostOffset < 0 || includeOffset > hostOffset || strings.Count(string(main), openSSHIncludeMarker) != 1 {
		t.Fatalf("main config=%q", main)
	}
	owned := string(readOpenSSHTestFile(t, filepath.Join(directory, "paperboat_config")))
	for _, required := range []string{"Host *.machines.example.test", "Match host box.machines.example.test user \"pbt\"", "ProxyCommand " + config.ProxyCommand, "KnownHostsCommand " + config.KnownHostsCommand, "IdentityAgent \"" + config.AgentSocket + "\"", "IdentityFile \"" + config.IdentityFile + "\"", "IdentitiesOnly yes", "BatchMode yes", "PasswordAuthentication no", "KbdInteractiveAuthentication no", "StrictHostKeyChecking yes", "CheckHostIP no", "UserKnownHostsFile none", "GlobalKnownHostsFile none"} {
		if !strings.Contains(owned, required) {
			t.Fatalf("owned config missing %q: %q", required, owned)
		}
	}
	replay, err := InstallOpenSSHConfig(config)
	if err != nil || replay.Changed {
		t.Fatalf("replay=%+v error=%v", replay, err)
	}
	uninstalled, err := UninstallOpenSSHConfig(home, uint32(os.Getuid()))
	if err != nil || !uninstalled.Changed {
		t.Fatalf("uninstalled=%+v error=%v", uninstalled, err)
	}
	if final := readOpenSSHTestFile(t, filepath.Join(directory, "config")); string(final) != string(original) {
		t.Fatalf("final config=%q want=%q", final, original)
	}
	for _, name := range []string{"paperboat_config", ".paperboat-config-install-v1.json", ".paperboat-config-transaction-v1.json"} {
		if _, err := os.Lstat(filepath.Join(directory, name)); !os.IsNotExist(err) {
			t.Fatalf("%s remains after uninstall: %v", name, err)
		}
	}
	second, err := UninstallOpenSSHConfig(home, uint32(os.Getuid()))
	if err != nil || second.Changed {
		t.Fatalf("second uninstall=%+v error=%v", second, err)
	}
}

func TestOpenSSHConfigRendersCanonicalAliasPortWithoutUser(t *testing.T) {
	home := openSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "win-target-windows-e2e-fresh", User: "Tester", Port: 38222}}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	owned := string(readOpenSSHTestFile(t, filepath.Join(home, ".ssh", "paperboat_config")))
	want := "Host win-target-windows-e2e-fresh.machines.example.test\n    Port 38222\n"
	if !strings.Contains(owned, want) {
		t.Fatalf("owned config missing authoritative target: %q", owned)
	}
	if strings.Contains(owned, "Win-target-Windows-E2E-Fresh.machines.example.test") {
		t.Fatalf("managed config contains a noncanonical machine name: %q", owned)
	}
	if strings.Contains(owned, "\n    User ") {
		t.Fatalf("managed config must not override the invoking OpenSSH user: %q", owned)
	}
	if err := ValidateInstalledOpenSSHConfig(home, uint32(os.Getuid()), config.AgentSocket, config.Endings); err != nil {
		t.Fatal(err)
	}
}

func TestOpenSSHConfigRemovesCreatedMainConfigOnUninstall(t *testing.T) {
	home := openSSHTestHome(t)
	if _, err := InstallOpenSSHConfig(openSSHTestConfig(home)); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallOpenSSHConfig(home, uint32(os.Getuid())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".ssh", "config")); !os.IsNotExist(err) {
		t.Fatalf("created main config remains: %v", err)
	}
}

func TestGeneratedOpenSSHConfigIsAcceptedByInstalledClient(t *testing.T) {
	executable, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH client is not installed")
	}
	home := openSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "probe", User: "pbt", Port: 22}}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-G", "-F", filepath.Join(home, ".ssh", "paperboat_config"), "-l", "pbt", "probe.machines.example.test")
	var stderr bytes.Buffer
	var stdout bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("OpenSSH rejected generated config: %v: %s", err, stderr.String())
	}
	effective := strings.ToLower(stdout.String())
	for _, required := range []string{"identitiesonly yes", "batchmode yes", "passwordauthentication no", "kbdinteractiveauthentication no"} {
		if !strings.Contains(effective, required+"\n") {
			t.Fatalf("OpenSSH effective config missing %q:\n%s", required, stdout.String())
		}
	}
}

func TestInstalledOpenSSHConfigResolvesEditorHostAlias(t *testing.T) {
	executable, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH client is not installed")
	}
	home := openSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "editor-host", User: "remote-user", Port: 38222}}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-G", "-F", filepath.Join(home, ".ssh", "config"), "editor-host.machines.example.test")
	command.Env = openSSHTestEnvironment(home)
	var stderr bytes.Buffer
	var stdout bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("OpenSSH rejected the installed editor target: %v: %s", err, stderr.String())
	}
	effective := strings.ToLower(stdout.String())
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"user " + strings.ToLower(current.Username) + "\n", "port 38222\n", "canonicalizehostname false\n", "proxycommand \"/usr/local/bin/pb\" internal ssh-proxy --host %h --port %p\n"} {
		if !strings.Contains(effective, required) {
			t.Fatalf("effective editor target missing %q:\n%s", required, stdout.String())
		}
	}
	if strings.Contains(effective, "user remote-user\n") {
		t.Fatalf("plain OpenSSH unexpectedly inherited the target setup user:\n%s", stdout.String())
	}
}

// The managed key (pb's agent, the public key file, no password, no prompt) is configured only for the
// user who set pb up. Every other user connects through the same ProxyCommand and host-key trust and is
// left to OpenSSH's normal authentication: their own agent and keys, a password, a prompt.
func TestInstalledOpenSSHConfigOffersTheManagedKeyOnlyToTheSetupUser(t *testing.T) {
	executable, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH client is not installed")
	}
	home := openSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "homelab", User: "pbt", Port: 22}}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	effective := func(user string) string {
		t.Helper()
		command := exec.Command(executable, "-G", "-F", filepath.Join(home, ".ssh", "config"), "-l", user, "homelab.machines.example.test")
		command.Env = openSSHTestEnvironment(home)
		var stderr bytes.Buffer
		var stdout bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil {
			t.Fatalf("OpenSSH rejected the installed target for %s: %v: %s", user, err, stderr.String())
		}
		return strings.ToLower(stdout.String())
	}
	managed := effective("pbt")
	for _, required := range []string{"identitiesonly yes\n", "batchmode yes\n", "passwordauthentication no\n", "kbdinteractiveauthentication no\n", "identityagent " + strings.ToLower(config.AgentSocket) + "\n", "identityfile " + strings.ToLower(config.IdentityFile) + "\n", "certificatefile " + strings.ToLower(ManagedCertificatePath(home, "homelab")) + "\n", "port 22\n", "proxycommand \"/usr/local/bin/pb\" internal ssh-proxy"} {
		if !strings.Contains(managed, required) {
			t.Fatalf("setup user is missing %q:\n%s", required, managed)
		}
	}
	other := effective("bob")
	for _, required := range []string{"user bob\n", "port 22\n", "proxycommand \"/usr/local/bin/pb\" internal ssh-proxy", "knownhostscommand ", "stricthostkeychecking true\n"} {
		if !strings.Contains(other, required) {
			t.Fatalf("another user does not get Paperboat's transport and host-key trust, missing %q:\n%s", required, other)
		}
	}
	for _, forbidden := range []string{"identitiesonly yes", "batchmode yes", "passwordauthentication no", "kbdinteractiveauthentication no", strings.ToLower(config.AgentSocket), strings.ToLower(config.IdentityFile)} {
		if strings.Contains(other, forbidden) {
			t.Fatalf("another user is forced into the managed key (%q):\n%s", forbidden, other)
		}
	}
	if !strings.Contains(other, "passwordauthentication yes\n") || !strings.Contains(other, "batchmode no\n") {
		t.Fatalf("another user cannot use a password or a prompt:\n%s", other)
	}
}

func openSSHTestEnvironment(home string) []string {
	environment := make([]string, 0, len(os.Environ())+1)
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "HOME=") {
			continue
		}
		environment = append(environment, value)
	}
	return append(environment, "HOME="+home)
}

func TestOpenSSHConfigRejectsConflictsSymlinksAndModifiedOwnedState(t *testing.T) {
	home := openSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	conflicting := "Host *.machines.example.test\n    ProxyCommand /tmp/other-proxy %h %p\n"
	if err := os.WriteFile(filepath.Join(directory, "config"), []byte(conflicting), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := InstallOpenSSHConfig(openSSHTestConfig(home))
	var optionConflict *OpenSSHOptionConflict
	if !errors.As(err, &optionConflict) || optionConflict.Line != 2 || optionConflict.Option != "ProxyCommand" || optionConflict.Existing != "/tmp/other-proxy %h %p" {
		t.Fatalf("option conflict=%+v error=%v", optionConflict, err)
	}
	if err := os.Remove(filepath.Join(directory, "config")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "outside-config")
	if err := os.WriteFile(target, []byte("Host outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(directory, "config")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := InstallOpenSSHConfig(openSSHTestConfig(home)); err == nil {
		t.Fatal("symlinked main config was accepted")
	}
	if string(readOpenSSHTestFile(t, target)) != "Host outside\n" {
		t.Fatal("symlink target was modified")
	}
	if err := os.Remove(filepath.Join(directory, "config")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallOpenSSHConfig(openSSHTestConfig(home)); err != nil {
		t.Fatal(err)
	}
	ownedPath := filepath.Join(directory, "paperboat_config")
	if err := os.WriteFile(ownedPath, []byte("Host attacker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallOpenSSHConfig(home, uint32(os.Getuid())); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("modified owned state error=%v", err)
	}
}

func TestOpenSSHOptionConflictOmitsConfiguredCommandValues(t *testing.T) {
	err := &OpenSSHOptionConflict{Line: 12, Option: "ProxyCommand", Existing: "/tmp/private-agent --token secret", Required: "/home/private-user/pb --known-hosts"}
	if !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("conflict sentinel lost: %v", err)
	}
	for _, private := range []string{"private-agent", "secret", "private-user", "known-hosts"} {
		if strings.Contains(err.Error(), private) {
			t.Fatalf("conflict error exposed configured value %q: %q", private, err)
		}
	}
	if got, want := err.Error(), "Paperboat OpenSSH configuration conflicts with existing state: line 12 contains a conflicting ProxyCommand"; got != want {
		t.Fatalf("conflict error=%q want=%q", got, want)
	}
	var classified interface {
		DiagnosticStage() string
		DiagnosticCode() string
	}
	if !errors.As(err, &classified) || classified.DiagnosticStage() != "command" || classified.DiagnosticCode() != "managed_ssh_failed" {
		t.Fatalf("conflict classification missing: %#v", err)
	}
}

func TestOpenSSHConfigBoundaryClassifiesValidationFailure(t *testing.T) {
	err := ValidateInstalledOpenSSHConfig("relative-private-home", 0, "", testEndings)
	if !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("invalid home error=%v", err)
	}
	var classified interface {
		DiagnosticStage() string
		DiagnosticCode() string
	}
	if !errors.As(err, &classified) || classified.DiagnosticStage() != "command" || classified.DiagnosticCode() != "managed_ssh_failed" {
		t.Fatalf("configuration validation classification missing: %T %v", err, err)
	}
	if strings.Contains(err.Error(), "relative-private-home") {
		t.Fatalf("configuration error exposed path: %q", err)
	}
}

func TestOpenSSHConfigRecoversInterruptedTransaction(t *testing.T) {
	home := openSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	config := openSSHTestConfig(home)
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	main := readOpenSSHTestFile(t, filepath.Join(directory, "config"))
	owned := readOpenSSHTestFile(t, filepath.Join(directory, "paperboat_config"))
	var record openSSHInstallRecord
	if err := json.Unmarshal(readOpenSSHTestFile(t, filepath.Join(directory, ".paperboat-config-install-v1.json")), &record); err != nil {
		t.Fatal(err)
	}
	transaction := openSSHTransaction{
		Version: 1, OriginalMain: encodeOpenSSHBytes(main), OriginalMainSet: true,
		OriginalOwned: encodeOpenSSHBytes(owned), OriginalOwnSet: true, OriginalRecord: &record,
		NextMain: encodeOpenSSHBytes(main), NextMainSet: true,
		NextOwned: encodeOpenSSHBytes([]byte("partial replacement\n")), NextOwnedSet: true,
	}
	journal, _ := json.Marshal(transaction)
	if err := os.WriteFile(filepath.Join(directory, ".paperboat-config-transaction-v1.json"), append(journal, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "paperboat_config"), []byte("partial replacement\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := InstallOpenSSHConfig(config)
	if err != nil || recovered.Changed {
		t.Fatalf("recovered=%+v error=%v", recovered, err)
	}
	if value := readOpenSSHTestFile(t, filepath.Join(directory, "paperboat_config")); string(value) != string(owned) {
		t.Fatalf("recovered owned config=%q", value)
	}
	if _, err := os.Lstat(filepath.Join(directory, ".paperboat-config-transaction-v1.json")); !os.IsNotExist(err) {
		t.Fatalf("journal remains: %v", err)
	}
}

func TestUninstallOpenSSHConfigTakesTheIncludeOutOfAReadableConfig(t *testing.T) {
	home := openSSHTestHome(t)
	uid, path := uint32(os.Getuid()), filepath.Join(home, ".ssh", "config")
	if err := os.WriteFile(path, []byte("Host mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallOpenSSHConfig(openSSHTestConfig(home)); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "dotfile")
	if err := errors.Join(os.Rename(path, target), os.Symlink(target, path)); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallOpenSSHConfig(home, uid); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("a link in place of the config: %v", err)
	}
	if err := errors.Join(os.Rename(target, path), os.Chmod(path, 0o644)); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallOpenSSHConfig(home, uid); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if value := readOpenSSHTestFile(t, path); err != nil || info.Mode().Perm() != 0o644 || string(value) != "Host mine\n" {
		t.Fatalf("config=%q mode=%v error=%v", value, info, err)
	}
}

func openSSHTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

func openSSHTestConfig(home string) OpenSSHConfig {
	return OpenSSHConfig{Endings: testEndings,
		Home: home, OwnerUID: uint32(os.Getuid()),
		ProxyCommand:         "\"/usr/local/bin/pb\" internal ssh-proxy --host %h --port %p",
		KnownHostsCommand:    "\"/usr/local/bin/pb\" internal ssh-known-hosts --host %h --port %p",
		LANKnownHostsCommand: "\"/usr/local/bin/pb\" internal ssh-known-hosts --host %h --port %p --key %K",
		AgentSocket:          filepath.Join(home, ".paperboat", "run", "ssh-agent.sock"),
		IdentityFile:         ManagedIdentityPublicKeyPath(home),
		// The shell's true: `ssh -G` runs the Match exec, and it must succeed for the managed options to apply.
		CertificateCommand: "true",
	}
}

func readOpenSSHTestFile(t *testing.T, path string) []byte {
	t.Helper()
	value, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// Every machine pb can have fits in the file, which pb then still takes for its own and OpenSSH reads.
func TestOpenSSHConfigHoldsAThousandWindowsMachines(t *testing.T) {
	home := openSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = thousandWindowsMachines()
	for _, changed := range []bool{true, false} {
		if result, err := InstallOpenSSHConfig(config); err != nil || result.Changed != changed {
			t.Fatalf("install: %+v, %v", result, err)
		}
	}
	if err := ValidateInstalledOpenSSHConfig(home, uint32(os.Getuid()), config.AgentSocket, config.Endings); err != nil {
		t.Fatal(err)
	}
	size := len(readOpenSSHTestFile(t, filepath.Join(home, ".ssh", "paperboat_config")))
	t.Logf("%d bytes for 1000 machines", size)
	if size > maxOpenSSHConfigSize/8 { // the journal holds it twice, encoded
		t.Fatalf("%d bytes", size)
	}
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH client is not installed")
	}
	output, err := exec.Command(ssh, "-G", "-F", filepath.Join(home, ".ssh", "paperboat_config"), "-l", "ChristopherMontgomer", "machine-0999.machines.example.test").CombinedOutput()
	if err != nil || !strings.Contains(string(output), "identityagent "+config.AgentSocket) {
		t.Fatalf("ssh -G: %v\n%s", err, output)
	}
}

func TestOwnedOpenSSHListsTheSpellingsOfAWindowsUserAndKeepsOthersExact(t *testing.T) {
	owned := ownedOpenSSH{
		Agent: `/run/pb/agent.sock`, Identity: `/home/u/.ssh/pb.pub`, ProxyCommand: "pb __ssh-proxy %h", KnownHostsCommand: "pb __known-hosts %H", LANKnownHostsCommand: "pb lan", CertificateCommand: "'/usr/local/bin/pb'",
		Targets: []OpenSSHAliasTarget{
			{Alias: "win-target", User: "Tester", Port: 47723, AnyCaseUser: true},
			{Alias: "runner", User: "runneradmin", Port: 40925, AnyCaseUser: true},
			{Alias: "linux", User: "Deploy", Port: 22},
		},
	}
	rendered, err := formatOwnedOpenSSH(testEndings, owned)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	// OpenSSH users are case-sensitive and ssh_config(5) patterns have only * ? and !: a Windows target lists the registered
	// spelling, the lowercase and uppercase ones and those with a capital first letter and at most one more; a Linux or macOS user stays exactly as registered.
	for _, want := range []string{
		`Match host win-target.machines.example.test user "Tester,tester,TESTER,TEster,TeSter,`,
		`Match host runner.machines.example.test user "runneradmin,RUNNERADMIN,Runneradmin,`,
		`,RunnerAdmin,`,
		`Match host linux.machines.example.test user "Deploy"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("fragment lacks %q:\n%s", want, text)
		}
	}
	parsed, ok := parseOwnedOpenSSH(rendered, testEndings)
	if !ok || len(parsed.Targets) != 3 || parsed.Targets[0].User != "Tester" || !parsed.Targets[0].AnyCaseUser || !parsed.Targets[1].AnyCaseUser || parsed.Targets[2].User != "Deploy" || parsed.Targets[2].AnyCaseUser {
		t.Fatalf("the fragment must parse back to the registered users and their case rules: ok=%v %+v", ok, parsed.Targets)
	}
	if _, ok := parseOwnedOpenSSH([]byte(strings.Replace(text, `"Tester,tester,TESTER,`, `"Tester,tester,TESTER,Tester,`, 1)), testEndings); ok {
		t.Fatal("a spelling list other than ours must not parse as ours")
	}
}

// A fragment pb wrote in an earlier format (here: without the certificate lines) is replaced on install: the recorded
// hash proves it is pb's own, unedited. An edited fragment is still refused.
func TestOpenSSHConfigInstallReplacesAnEarlierFormatItWrote(t *testing.T) {
	home := managedSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "box", User: "pbt", Port: 22}}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(home, ".ssh")
	ownedPath, recordPath := filepath.Join(directory, "paperboat_config"), filepath.Join(directory, ".paperboat-config-install-v1.json")
	rewrite := func(owned []byte, recordHash bool) {
		t.Helper()
		if err := os.WriteFile(ownedPath, owned, 0o600); err != nil {
			t.Fatal(err)
		}
		if !recordHash {
			return
		}
		var record openSSHInstallRecord
		if err := json.Unmarshal(readOpenSSHTestFile(t, recordPath), &record); err != nil {
			t.Fatal(err)
		}
		record.OwnedHash = hashOpenSSHBytes(owned)
		value, _ := json.Marshal(record)
		if err := os.WriteFile(recordPath, value, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	earlier := bytes.NewBuffer(nil)
	for _, line := range strings.SplitAfter(string(readOpenSSHTestFile(t, ownedPath)), "\n") {
		if strings.HasPrefix(line, "    CertificateFile ") {
			continue
		}
		if before, _, ok := strings.Cut(line, ` exec "`); ok {
			line = before + "\n"
		}
		earlier.WriteString(line)
	}
	rewrite(earlier.Bytes(), true)
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatalf("install over the earlier format pb wrote: %v", err)
	}
	if !bytes.Contains(readOpenSSHTestFile(t, ownedPath), []byte("    CertificateFile ")) {
		t.Fatal("the earlier fragment was not replaced")
	}
	if err := os.Remove(ownedPath); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallOpenSSHConfig(config); err != nil {
		t.Fatalf("restore a deleted fragment: %v", err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, uint32(os.Getuid()), config.AgentSocket, config.Endings); err != nil {
		t.Fatal(err)
	}
	rewrite(append(readOpenSSHTestFile(t, ownedPath), "# edited\n"...), false)
	if _, err := InstallOpenSSHConfig(config); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Fatalf("an edited fragment was replaced: %v", err)
	}
}

// A user moved pb's Include line under a Host block: OpenSSH then applies it to that host only.
func TestOpenSSHConfigMovedIncludeIsRepaired(t *testing.T) {
	const line = "Include ~/.ssh/paperboat_config # paperboat-managed-ssh-include-v1\n"
	for _, start := range []string{"# top\n", "# no newline"} {
		for _, test := range []struct{ name, moved, repaired, removed string }{
			{"nested", "# top\nHost x\n  User a\n  " + line + "  Port 2\n", "# top\n" + line + "Host x\n  User a\n  Port 2\n", "# top\nHost x\n  User a\n  Port 2\n"},
			{"equals", "Host=x\n" + line, line + "Host=x\n", "Host=x\n"},
			{"commented", "# top\n# " + line + "Host x\n", "# top\n# " + line + "Host x\n", "# top\nHost x\n"},
		} {
			for _, repair := range []bool{true, false} {
				home, config := openSSHTestHome(t), OpenSSHConfig{}
				config = openSSHTestConfig(home)
				path := filepath.Join(home, ".ssh", "config")
				read := func() string { value, _ := os.ReadFile(path); return string(value) }
				write := func(value string) {
					if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				write(start)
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
}
