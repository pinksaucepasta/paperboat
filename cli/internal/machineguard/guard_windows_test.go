//go:build windows

package machineguard

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard/wfp"
	"golang.org/x/sys/windows"
)

const windowsAcceptanceIP = "127.100.23.231"

// The acceptance runs in several processes of one task (installed guard, LocalSystem probes); the task owner gives
// them one port pair through the environment, so a run avoids whatever else listens on this host. 46392 and 46393
// are used when it is unset. The guard service, its pipe, the address and the C:\Users\Public files are host-wide,
// so two acceptance runs on one host still exclude each other.
const windowsAcceptancePortEnv = "PAPERBOAT_WINDOWS_GUARD_PORT"

func windowsAcceptancePort() int {
	if port, err := strconv.Atoi(os.Getenv(windowsAcceptancePortEnv)); err == nil && port > 0 && port < 65535 {
		return port
	}
	return 46392
}

const windowsProbeRequest = `C:\Users\Public\paperboat-machineguard-probe.request`
const windowsProbeResult = `C:\Users\Public\paperboat-machineguard-probe.result`
const windowsGuardStop = `C:\Users\Public\paperboat-machineguard-stop`

func TestWindowsMalformedPrefacesDoNotStopGuard(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_TEST") != "1" {
		t.Skip("requires task-owned installed Windows guard")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	malformed, err := winio.DialPipeAccessImpLevel(ctx, DefaultSocket(), pipeClientAccess, winio.PipeImpLevelImpersonation)
	if err != nil {
		t.Fatal(err)
	}
	if err = verifySystemPipe(malformed); err != nil {
		malformed.Close()
		t.Fatal(err)
	}
	_, _ = malformed.Write(bytes.Repeat([]byte{'x'}, len(pipeClientPreface)))
	malformed.Close()
	client, err := Connect(ctx, DefaultSocket())
	if err != nil {
		t.Fatal("valid control client after malformed preface", err)
	}
	defer client.Close()
	ip := netip.MustParseAddr("127.100.23.233")
	if _, err = client.Status(ctx); err != nil { // learns the guard's claims feature
		t.Fatal(err)
	}
	listener, _, err := client.AcquireMachine(ctx, "account-1", "machine-2", "prefaceguard.local.example.test", ip, windowsAcceptancePort()+1)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.ApplyPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	proxy := listener.(*windowsOwnedListener).windowsProxyListener
	badBroker, err := winio.DialPipeAccessImpLevel(ctx, proxy.path, pipeClientAccess, winio.PipeImpLevelImpersonation)
	if err != nil {
		t.Fatal(err)
	}
	if err = verifySystemPipe(badBroker); err != nil {
		badBroker.Close()
		t.Fatal(err)
	}
	_, _ = badBroker.Write(bytes.Repeat([]byte{'y'}, len(pipeClientPreface)))
	badBroker.Close()
	accepted := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			conn.Close()
		}
		accepted <- acceptErr
	}()
	probe, err := net.DialTimeout("tcp4", net.JoinHostPort("127.100.23.233", strconv.Itoa(windowsAcceptancePort()+1)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	if err = <-accepted; err != nil {
		t.Fatal("valid broker client after malformed preface", err)
	}
}

func TestWindowsProtectedGuardAcceptance(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_TEST") != "1" {
		t.Skip("requires task-owned installed Windows guard")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, err := Connect(ctx, DefaultSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer os.WriteFile(windowsGuardStop, []byte("stop"), 0600)
	ip := netip.MustParseAddr(windowsAcceptanceIP)
	if _, err = client.Status(ctx); err != nil { // learns the guard's claims feature
		t.Fatal(err)
	}
	listener, _, err := client.AcquireMachine(ctx, "account-1", "machine-1", "taskguard.local.example.test", ip, windowsAcceptancePort())
	if err != nil {
		t.Fatal(err)
	}
	if err = client.ApplyPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err = client.ReplaceNames(ctx, map[string]netip.Addr{"taskguard.local.example.test": ip}); err != nil {
		t.Fatal(err)
	}
	status, err := client.Status(ctx)
	if err != nil || status.LoopbackCIDR != "127.100.0.0/16" || status.Version == "" {
		t.Fatalf("guard status=%+v err=%v", status, err)
	}
	windowsSystemProbe(t, "tcp")
	accepted := make(chan error, 1)
	go func() {
		conn, e := listener.Accept()
		if e != nil {
			accepted <- e
			return
		}
		defer conn.Close()
		buffer, readErr := io.ReadAll(conn)
		e = readErr
		if e == nil && !bytes.Equal(buffer, []byte("ping")) {
			e = errors.New("unexpected protected listener bytes")
		}
		if e == nil {
			_, e = conn.Write([]byte("pong"))
		}
		accepted <- e
	}()
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort(windowsAcceptanceIP, strconv.Itoa(windowsAcceptancePort())), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err = conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	_, err = conn.Read(reply)
	conn.Close()
	if err != nil || !bytes.Equal(reply, []byte("pong")) {
		select {
		case acceptErr := <-accepted:
			t.Fatalf("protected bytes=%q err=%v accept=%v", reply, err, acceptErr)
		case <-time.After(time.Second):
			t.Fatalf("protected bytes=%q err=%v accept did not finish", reply, err)
		}
	}
	if err = <-accepted; err != nil {
		t.Fatal(err)
	}
	checkUDPLease(t, client, "taskguard.local.example.test", ip, windowsAcceptancePort(), func(string) { windowsSystemProbe(t, "udp") })
}

// windowsSystemProbe has the guard's test process ask the protected address as LocalSystem, which must not reach it.
func windowsSystemProbe(t *testing.T, protocol string) {
	t.Helper()
	_ = os.Remove(windowsProbeResult)
	if err := os.WriteFile(windowsProbeRequest, []byte(protocol), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(windowsProbeResult)
	defer os.Remove(windowsProbeRequest)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		result, err := os.ReadFile(windowsProbeResult)
		if err == nil && len(result) > 0 {
			if string(result) != protocol+" denied" {
				t.Fatalf("LocalSystem cross-owner probe result %q", result)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("LocalSystem cross-owner probe did not finish")
		}
	}
}

func TestWindowsProtectedGuardSystemDenied(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_SYSTEM_PROBE") != "1" {
		t.Skip("requires LocalSystem probe")
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	system, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil || user == nil || !user.User.Sid.Equals(system) {
		t.Fatal("probe is not LocalSystem")
	}
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort(windowsAcceptanceIP, strconv.Itoa(windowsAcceptancePort())), 500*time.Millisecond)
	if err == nil {
		conn.Close()
		t.Fatal("LocalSystem reached another SID's protected listener")
	}
}
func TestWindowsProtectedGuardPersistentDeny(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_DENY") != "1" {
		t.Skip("requires installed Windows guard policy")
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(windowsAcceptancePort())))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort(windowsAcceptanceIP, strconv.Itoa(windowsAcceptancePort())), 500*time.Millisecond)
	if err == nil {
		conn.Close()
		t.Fatal("withdrawn protected address reached wildcard listener")
	}
}
func TestWindowsRemoveOwnedGuardPolicy(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_CLEANUP") != "1" {
		t.Skip("cleanup only")
	}
	if err := wfp.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
}
func TestWindowsGuardServerProcess(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_SERVER") != "1" {
		t.Skip("task-owned LocalSystem server only")
	}
	t.Setenv("PAPERBOAT_WINDOWS_GUARD_TRACE", "1")
	_ = os.Remove(windowsGuardStop)
	defer os.Remove(windowsGuardStop)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for {
			if _, err := os.Stat(windowsGuardStop); err == nil {
				cancel()
				return
			}
			if protocol, err := os.ReadFile(windowsProbeRequest); err == nil && len(protocol) > 0 {
				address, answer := net.JoinHostPort(windowsAcceptanceIP, strconv.Itoa(windowsAcceptancePort())), " denied"
				if string(protocol) == "udp" {
					if _, err = askUDP(address, "foreign"); err == nil {
						answer = " allowed"
					}
				} else if conn, err := net.DialTimeout("tcp4", address, 500*time.Millisecond); err == nil {
					conn.Close()
					answer = " allowed"
				}
				_ = os.WriteFile(windowsProbeResult, append(protocol, answer...), 0600)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if err := Serve(ctx, Config{LoopbackCIDR: "127.100.0.0/16", BrowserDomain: testBrowserDomain}); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestWindowsProtectedDirectoryACLProbe(t *testing.T) {
	if os.Getenv("PAPERBOAT_WINDOWS_GUARD_ACL_PROBE") != "1" {
		t.Skip("requires LocalSystem ACL probe")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	system, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil || user == nil || !user.User.Sid.Equals(system) {
		t.Fatal("ACL probe is not LocalSystem")
	}
	if err = protectedDirectory(DefaultStateDir, 0700); err != nil {
		t.Fatalf("restored read-only ancestor rejected: %v", err)
	}
	foreign := `C:\ProgramData\Paperboat\MachineGuardForeignProbe`
	if err = os.Mkdir(foreign, 0700); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	defer os.RemoveAll(foreign)
	users, _ := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	dacl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{
		{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_GROUP, TrusteeValue: windows.TrusteeValueFromSID(users)}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(foreign, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	before, err := windows.GetNamedSecurityInfo(foreign, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if err = protectedDirectory(foreign, 0700); err == nil {
		t.Fatal("writable foreign ancestor accepted")
	}
	after, getErr := windows.GetNamedSecurityInfo(foreign, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if getErr != nil || before.String() != after.String() {
		t.Fatalf("rejected foreign ACL was mutated: %v", getErr)
	}
}
