package windowsopenssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"golang.org/x/crypto/ssh"
)

// Windows' own sshd reads the line Paperboat writes: a managed certificate logs in from the bridge's address and not
// from 127.0.0.1, as a tunnel to sshd would. The unix twin is managedssh.TestRealSSHDHonoursTheManagedCALines.
func TestRealWindowsSSHDTakesManagedCertificatesOnlyFromTheBridge(t *testing.T) {
	sshdPath := ""
	for _, path := range []string{filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "sshd.exe"), filepath.Join(os.Getenv("ProgramFiles"), "OpenSSH", "sshd.exe")} {
		if _, err := os.Stat(path); err == nil && sshdPath == "" {
			sshdPath = path
		}
	}
	if sshdPath == "" && runtime.GOARCH == "arm64" {
		// GitHub's ARM image has no sshd, and tools/ci/windows-test.sh takes a skipped elevated test for one that is gone.
		t.Run("login", func(t *testing.T) { t.Skip("sshd.exe is not installed") })
		return
	}
	if sshdPath == "" {
		t.Skip("sshd.exe is not installed")
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	name := current.Username[strings.LastIndexByte(current.Username, '\\')+1:]
	newKey := func() (ssh.Signer, []byte) {
		t.Helper()
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(private, "")
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(private)
		if err != nil {
			t.Fatal(err)
		}
		return signer, pem.EncodeToMemory(block)
	}
	ca, _ := newKey()
	client, _ := newKey()
	_, hostKey := newKey()

	const principal = "pb:machine_1"
	root := filepath.Join(t.TempDir(), "ssh")
	caLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ca.PublicKey())))
	if _, err := ReconcileAuthorizedKeysContext(t.Context(), root, []string{caLine}, principal, nil); err != nil {
		t.Fatal(err)
	}
	hostKeyPath, configPath := filepath.Join(root, "host"), filepath.Join(root, "sshd_config")
	if err := os.WriteFile(hostKeyPath, hostKey, 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr)
	_ = listener.Close()
	config := fmt.Sprintf("ListenAddress 127.0.0.1\nPort %d\nHostKey %s\nPidFile %s\nAuthorizedKeysFile %s\nStrictModes no\nPasswordAuthentication no\nLogLevel DEBUG1\n",
		address.Port, filepath.ToSlash(hostKeyPath), filepath.ToSlash(filepath.Join(root, "sshd.pid")), filepath.ToSlash(filepath.Join(root, "authorized_keys", "paperboat")))
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	log := &sshdLog{}
	sshd := exec.CommandContext(ctx, sshdPath, "-D", "-e", "-f", configPath)
	sshd.Stderr = log
	sshd.WaitDelay = 5 * time.Second
	if err := sshd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = sshd.Wait() }()

	now := time.Now()
	certificate := &ssh.Certificate{Key: client.PublicKey(), CertType: ssh.UserCert, KeyId: "paperboat:user_a:session_a:machine_1", ValidPrincipals: []string{name, principal},
		ValidAfter: uint64(now.Add(-time.Minute).Unix()), ValidBefore: uint64(now.Add(time.Hour).Unix()),
		Permissions: ssh.Permissions{CriticalOptions: map[string]string{"source-address": wire.CertificateSourceAddress}}}
	if err := certificate.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewCertSigner(certificate, client)
	if err != nil {
		t.Fatal(err)
	}
	login := func(source netip.Addr) error {
		dialer := net.Dialer{Timeout: 5 * time.Second, LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(source, 0))}
		var connection net.Conn
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if connection, err = dialer.Dial("tcp", address.String()); err == nil || time.Now().After(deadline) {
				break
			}
		}
		if err != nil {
			t.Fatalf("sshd did not answer %s: %v\n%s", source, err, log)
		}
		defer connection.Close()
		_ = connection.SetDeadline(time.Now().Add(20 * time.Second))
		session, _, _, err := ssh.NewClientConn(connection, address.String(), &ssh.ClientConfig{User: name, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
		if err == nil {
			_ = session.Close()
		}
		return err
	}
	if err := login(wire.LoopbackSource("user_a")); err != nil {
		t.Fatalf("refused from the bridge's address: %v\n%s", err, log)
	}
	if err := login(netip.MustParseAddr("127.0.0.1")); err == nil {
		t.Fatalf("logged in from 127.0.0.1, past the bridge\n%s", log)
	}
	if !strings.Contains(log.String(), "not from a permitted") {
		t.Fatalf("127.0.0.1 was not refused for its address:\n%s", log)
	}
}

// sshdLog is sshd's stderr, read by the test while sshd still writes it.
type sshdLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *sshdLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *sshdLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }
