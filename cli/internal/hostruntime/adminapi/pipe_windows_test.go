//go:build windows

package adminapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func TestAdminPipeDescriptorCheck(t *testing.T) {
	good := []string{pipeSDDL, "O:BAD:P(A;;GA;;;SY)(A;;GA;;;BA)"}
	bad := []string{
		"O:SYD:P(A;;GA;;;SY)(A;;GWGR;;;AU)",    // AU may create instances
		"O:SYD:P(A;;GA;;;SY)(A;;GA;;;WD)",      // Everyone full
		"O:S-1-5-21-1-2-3-1001D:P(A;;GA;;;SY)", // owned by an ordinary account
	}
	for _, sddl := range good {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkAdminPipeDescriptor(descriptor); err != nil {
			t.Errorf("%s: refused: %v", sddl, err)
		}
	}
	for _, sddl := range bad {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkAdminPipeDescriptor(descriptor); err == nil {
			t.Errorf("%s: accepted", sddl)
		}
	}
}

func TestRoleForClient(t *testing.T) {
	previous := installSID
	t.Cleanup(func() { installSID = previous })
	installSID = func() (string, error) { return "S-1-5-21-1-2-3-1001", nil }
	cases := []struct {
		identity clientIdentity
		want     Role
	}{
		{clientIdentity{SID: systemSID.String()}, RoleAdmin},
		{clientIdentity{SID: "S-1-5-21-1-2-3-1002", Administrator: true}, RoleAdmin},
		{clientIdentity{SID: "S-1-5-21-1-2-3-1001"}, RoleUser},
		{clientIdentity{SID: "S-1-5-21-1-2-3-1002"}, RoleOther},
	}
	for _, c := range cases {
		if got := roleForClient(c.identity); got != c.want {
			t.Errorf("%+v: want %s, got %s", c.identity, c.want, got)
		}
	}
	installSID = func() (string, error) { return "", errors.New("not installed") }
	if got := roleForClient(clientIdentity{SID: "S-1-5-21-1-2-3-1001"}); got != RoleOther {
		t.Errorf("no record: want other, got %s", got)
	}
}

func testPipeName(t *testing.T) string {
	return fmt.Sprintf(`\\.\pipe\paperboat-admin-test-%d-%s`, os.Getpid(), strings.ReplaceAll(t.Name(), "/", "-"))
}

// A name someone already holds (a squat or a second service) must fail creation and name the pipe.
func TestListenPipeRefusesAHeldName(t *testing.T) {
	name := testPipeName(t)
	squat, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer squat.Close()
	listener, err := listenPipe(name)
	if err == nil {
		listener.Close()
		t.Fatal("listenPipe served beside an existing instance")
	}
	if !strings.Contains(err.Error(), name) || errors.Is(err, windows.ERROR_INVALID_OWNER) {
		t.Fatalf("want a held-name failure naming the pipe, got %v", err)
	}
}

// The test process is not SYSTEM, so a client must refuse it as the admin pipe's server before sending a byte.
func TestVerifyServerProcessRefusesANonSystemServer(t *testing.T) {
	name := testPipeName(t)
	// pipeSDDL without the SYSTEM owner, which only SYSTEM may set.
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: pipeSDDL[len("O:SYG:SY"):]})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			defer conn.Close()
			_, _ = conn.Read(make([]byte, 1))
		}
	}()
	conn, err := winio.DialPipeAccessImpLevel(context.Background(), name, clientAccess, winio.PipeImpLevelIdentification)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = verifyServerProcess(conn)
	if err == nil || !strings.Contains(err.Error(), "not by the Paperboat service") {
		t.Fatalf("verifyServerProcess = %v, want refusal of a non-SYSTEM server", err)
	}
}
