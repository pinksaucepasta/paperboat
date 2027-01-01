//go:build darwin || linux

package managedssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A changed list of endings is reinstalled over the old one, and uninstall gives the user's own file back.
func TestOpenSSHConfigReinstallsAChangedListOfEndings(t *testing.T) {
	home := managedSSHTestHome(t)
	config := openSSHTestConfig(home)
	config.Targets = []OpenSSHAliasTarget{{Alias: "box", User: "pbt", Port: 22}}
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	const own = "Host *.exampleboat\n  ProxyJump bastion\n"
	write := func(value string) {
		if err := os.WriteFile(filepath.Join(directory, "config"), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Host other\n  User me\n")
	for _, endings := range [][]string{{testAliasDomain}, threeEndings.All(), {"exampleboat", "box.test", testAliasDomain}, {"box.test", testAliasDomain}, threeEndings.All()} {
		config.Endings = mustEndings(endings...)
		result, err := InstallOpenSSHConfig(config)
		if err != nil || !result.Changed || strings.Join(result.Endings.All(), " ") != strings.Join(endings, " ") {
			t.Fatalf("%q: %+v %v", endings, result, err)
		}
		if result, err := InstallOpenSSHConfig(config); err != nil || result.Changed {
			t.Fatalf("%q again: %+v %v", endings, result, err)
		}
		if err := ValidateInstalledOpenSSHConfig(home, config.OwnerUID, config.AgentSocket, config.Endings); err != nil {
			t.Fatalf("%q: %v", endings, err)
		}
	}
	// The user starts routing an ending themselves: it is theirs from the next install, the others stay.
	write(string(readOpenSSHTestFile(t, filepath.Join(directory, "config"))) + own)
	result, err := InstallOpenSSHConfig(config)
	if err != nil || !result.Changed || strings.Join(result.Endings.All(), " ") != "box.test "+testAliasDomain {
		t.Fatalf("own ending: %+v %v", result, err)
	}
	if err := ValidateInstalledOpenSSHConfig(home, config.OwnerUID, config.AgentSocket, config.Endings); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(readOpenSSHTestFile(t, filepath.Join(directory, "paperboat_config"))), "exampleboat") {
		t.Fatal("the fragment still takes the user's own ending")
	}
	if _, err := UninstallOpenSSHConfig(home, config.OwnerUID); err != nil {
		t.Fatal(err)
	}
	if got := string(readOpenSSHTestFile(t, filepath.Join(directory, "config"))); got != "Host other\n  User me\n"+own {
		t.Fatalf("config after uninstall: %q", got)
	}
}

// endingsHelper re-executes this test binary as the fragment's ProxyCommand (a TCP pipe) or its LAN KnownHostsCommand.
const endingsHelper = "PAPERBOAT_TEST_ENDINGS_HELPER"

func TestEndingsOpenSSHHelper(t *testing.T) {
	mode, value, ok := strings.Cut(os.Getenv(endingsHelper), "=")
	if !ok {
		t.Skip("only a helper process")
	}
	arguments := os.Args[len(os.Args)-3:]
	switch {
	case arguments[0] == "proxy":
		connection, err := net.Dial("tcp", mode)
		if err != nil {
			os.Exit(1)
		}
		go func() { _, _ = io.Copy(connection, os.Stdin); _ = connection.(*net.TCPConn).CloseWrite() }()
		_, _ = io.Copy(os.Stdout, connection)
	default:
		name, _ := threeEndings.Cut(arguments[1])
		lines, changed, err := LANKnownHosts([]string{filepath.Join(value, ".ssh", "known_hosts")}, name, arguments[1], 22, threeEndings, arguments[2])
		if err != nil {
			os.Exit(1)
		}
		if changed != "" {
			fmt.Fprintln(os.Stderr, "changed since "+changed)
		}
		_, _ = os.Stdout.Write(lines)
	}
	os.Exit(0)
}

// The real ssh, scp and git, over the installed configuration and a real sshd: every ending signs in with the managed
// key and the pinned host keys, beside the user's own entry for one of the endings. A LAN host's key is asked about once,
// whatever ending is used next, and a changed key is refused under all of them.
func TestSSHSCPAndGitWorkUnderEveryEnding(t *testing.T) {
	tools := map[string]string{}
	for _, tool := range []string{"ssh", "scp", "git", "sshd"} {
		path, err := exec.LookPath(tool)
		if err != nil && tool == "sshd" {
			path = "/usr/sbin/sshd"
			_, err = os.Stat(path)
		}
		if err != nil {
			t.Skipf("%s is unavailable", tool)
		}
		tools[tool] = path
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	home, root := managedSSHTestHome(t), shortRuntimeDirectory(t, "pb-endings-")
	managed, _ := testKey(t)
	agent, err := StartAgentService(t.Context(), AgentServiceConfig{RuntimeDirectory: root, Signer: managed, MaxConnections: 8, IdleTimeout: 30 * time.Second, DelegateTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Close() })
	if err := InstallManagedIdentityPublicKey(home, uint32(os.Getuid()), string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(managed.PublicKey())))); err != nil {
		t.Fatal(err)
	}
	hostKeyPath, ownKeyPath := filepath.Join(root, "host"), filepath.Join(root, "own")
	hostKey, ownKey := writeTestPrivateKey(t, hostKeyPath), writeTestPrivateKey(t, ownKeyPath)
	authorized := filepath.Join(root, "authorized")
	if err := os.WriteFile(authorized, append(ssh.MarshalAuthorizedKey(managed.PublicKey()), ssh.MarshalAuthorizedKey(ownKey.PublicKey())...), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr)
	_ = listener.Close()
	sshdConfig := filepath.Join(root, "sshd_config")
	startSSHD := func(hostKeyPath string) (stop func()) {
		t.Helper()
		if err := os.WriteFile(sshdConfig, []byte(fmt.Sprintf("ListenAddress 127.0.0.1\nPort %d\nHostKey %s\nPidFile none\nAuthorizedKeysFile %s\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nUsePAM no\nSubsystem sftp internal-sftp\n", address.Port, hostKeyPath, authorized)), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		sshd := exec.CommandContext(ctx, tools["sshd"], "-D", "-e", "-f", sshdConfig)
		if err := sshd.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if connection, err := net.DialTimeout("tcp", address.String(), 200*time.Millisecond); err == nil {
				_ = connection.Close()
				return func() { cancel(); _ = sshd.Wait() }
			} else if time.Now().After(deadline) {
				t.Fatalf("sshd did not start: %v", err)
			}
		}
	}
	stop := startSSHD(hostKeyPath)
	defer func() { stop() }()

	public := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(hostKey.PublicKey())))
	keys, err := ParseHostPublicKeys([]string{public})
	if err != nil {
		t.Fatal(err)
	}
	var pinned []byte
	for _, host := range threeEndings.Hosts("box") {
		lines, err := FormatKnownHosts(host, 22, keys)
		if err != nil {
			t.Fatal(err)
		}
		pinned = append(pinned, lines...)
	}
	pinnedPath := filepath.Join(root, "pinned")
	if err := os.WriteFile(pinnedPath, pinned, 0o600); err != nil {
		t.Fatal(err)
	}
	ownKnownHosts := filepath.Join(home, ".ssh", "known_hosts")
	mainPath := filepath.Join(home, ".ssh", "config")
	const own = "Host *.exampleboat\n  ServerAliveInterval 37\n"
	if err := os.WriteFile(mainPath, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := strconv.Quote(os.Args[0]) + " -test.run=^TestEndingsOpenSSHHelper$ -- "
	if _, err := InstallOpenSSHConfig(OpenSSHConfig{
		Endings: threeEndings, Home: home, OwnerUID: uint32(os.Getuid()), AgentSocket: agent.Socket(), IdentityFile: ManagedIdentityPublicKeyPath(home), CertificateCommand: "true",
		ProxyCommand: helper + "proxy %h %p", KnownHostsCommand: "/bin/cat " + strconv.Quote(pinnedPath), LANKnownHostsCommand: helper + "known %h %K",
		Targets: []OpenSSHAliasTarget{{Alias: "box", User: current.Username, Port: 22}},
	}); err != nil {
		t.Fatal(err)
	}
	// ssh finds ~ in the password database, not in this test's home: the same file with its Include made absolute.
	testConfig := filepath.Join(root, "config")
	if err := os.WriteFile(testConfig, []byte(strings.Replace(string(readOpenSSHTestFile(t, mainPath)), "~/.ssh/", filepath.Join(home, ".ssh")+"/", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(tool string, arguments ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, tools[tool], arguments...)
		command.Env = append(os.Environ(), endingsHelper+"="+address.String()+"="+home, "GIT_SSH_COMMAND="+tools["ssh"]+" -F "+testConfig, "GIT_CONFIG_GLOBAL=/dev/null")
		output, err := command.CombinedOutput()
		return string(output), err
	}
	repository := filepath.Join(root, "repository")
	if output, err := run("git", "init", "-q", "--bare", repository); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	payload := filepath.Join(root, "payload")
	if err := os.WriteFile(payload, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	for index, host := range threeEndings.Hosts("box") {
		if output, err := run("ssh", "-F", testConfig, current.Username+"@"+host, "echo signed-in"); err != nil || !strings.Contains(output, "signed-in") {
			t.Errorf("ssh %s: %v\n%s", host, err, output)
		}
		copied := filepath.Join(root, "copied-"+strconv.Itoa(index))
		if output, err := run("scp", "-F", testConfig, payload, current.Username+"@"+host+":"+copied); err != nil {
			t.Errorf("scp %s: %v\n%s", host, err, output)
		} else if value, _ := os.ReadFile(copied); string(value) != "payload" {
			t.Errorf("scp %s copied %q", host, value)
		}
		if output, err := run("git", "ls-remote", "ssh://"+current.Username+"@"+host+repository); err != nil {
			t.Errorf("git %s: %v\n%s", host, err, output)
		}
	}
	if output, err := run("ssh", "-F", testConfig, "-G", current.Username+"@box.exampleboat"); err != nil || !strings.Contains(output, "serveraliveinterval 37\n") {
		t.Errorf("the user's own setting for the ending is lost: %v\n%s", err, output)
	}
	if _, err := os.Stat(ownKnownHosts); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a machine's key reached the user's own known_hosts: %v", err)
	}

	// Published LAN hosts: the user's own key and known_hosts.
	lan := func(host, checking string) (string, error) {
		return run("ssh", "-F", testConfig, "-i", ownKeyPath, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "HashKnownHosts=yes", "-o", "UserKnownHostsFile="+ownKnownHosts,
			"-o", "GlobalKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking="+checking, current.Username+"@"+host, "echo signed-in")
	}
	for _, name := range []string{"nas.box", "192.168.1.50.box"} {
		hosts := threeEndings.Hosts(name)
		if output, err := lan(hosts[0], "yes"); err == nil {
			t.Fatalf("%s: an unknown host was trusted:\n%s", name, output)
		}
		if output, err := lan(hosts[0], "accept-new"); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, output)
		}
		for _, host := range hosts {
			if output, err := lan(host, "yes"); err != nil || !strings.Contains(output, "signed-in") {
				t.Errorf("%s asks about a host accepted as %s: %v\n%s", host, hosts[0], err, output)
			}
		}
	}
	if output, err := lan("files.box.exampleboat", "yes"); err == nil {
		t.Errorf("another service took over the trust:\n%s", output)
	}
	stop()
	changedKeyPath := filepath.Join(root, "changed")
	writeTestPrivateKey(t, changedKeyPath)
	stop = startSSHD(changedKeyPath)
	for _, host := range append(threeEndings.Hosts("nas.box"), threeEndings.Hosts("box")...) {
		if output, err := lan(host, "accept-new"); err == nil || !strings.Contains(output, "IDENTIFICATION HAS CHANGED") {
			t.Errorf("%s: a changed host key was not refused: %v\n%s", host, err, output)
		}
	}
}
