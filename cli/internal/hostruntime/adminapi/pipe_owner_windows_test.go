//go:build windows

package adminapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os/exec"
	"runtime"
	"testing"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

var (
	advapi32                = windows.NewLazySystemDLL("advapi32.dll")
	logonUserW              = advapi32.NewProc("LogonUserW")
	impersonateLoggedOnUser = advapi32.NewProc("ImpersonateLoggedOnUser")
)

// Trust is per OS user over the real pipe (elevated pass: it creates a throwaway local account). A process of another
// account, logged on and impersonated while it dials, asks to pin the owner: the SID check refuses it before the
// supervisor sees the request. Recorded as the login user, the same account is let through: the SID decides.
func TestAnotherOSUserCannotBindTheOwnerOverThePipe(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs the elevated pass: it creates a local account")
	}
	secret := make([]byte, 10)
	_, _ = rand.Read(secret)
	// 14 characters at most: net user asks a question (and fails without a console) for a longer password.
	name, password := "pbt"+hex.EncodeToString(secret[:4]), "Pb!"+hex.EncodeToString(secret[4:8])+"a9Z"
	if out, err := exec.Command("net", "user", name, password, "/add").CombinedOutput(); err != nil {
		t.Fatalf("create the other account: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("net", "user", name, "/delete").Run() })
	other := logOn(t, name, password)
	otherUser, err := other.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	ownToken := windows.GetCurrentProcessToken()
	ownUser, err := ownToken.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}

	pipe := testPipeName(t)
	listener, err := winio.ListenPipe(pipe, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;AU)"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sup := &fakeSupervisor{}
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, listener, sup) }()
	t.Cleanup(func() { cancel(); <-served })
	previous := installSID
	t.Cleanup(func() { installSID = previous })

	recorded := ownUser.User.Sid.String() // this test's own account is the computer's login user
	installSID = func() (string, error) { return recorded, nil }
	if response := bindOwnerAs(t, pipe, other); response.OK || response.Code != CodeRoleRequired || len(sup.called()) != 0 {
		t.Fatalf("another OS user pinned the owner: %+v, supervisor %v", response, sup.called())
	}
	recorded = otherUser.User.Sid.String() // the same account, now the recorded login user
	if response := bindOwnerAs(t, pipe, other); !response.OK || len(sup.called()) != 1 {
		t.Fatalf("the recorded login user was refused: %+v, supervisor %v", response, sup.called())
	}
}

func logOn(t *testing.T, name, password string) windows.Token {
	t.Helper()
	user, _ := windows.UTF16PtrFromString(name)
	domain, _ := windows.UTF16PtrFromString(".")
	secret, _ := windows.UTF16PtrFromString(password)
	var token windows.Token
	const logonNetwork, providerDefault = 3, 0
	if ok, _, err := logonUserW.Call(uintptr(unsafe.Pointer(user)), uintptr(unsafe.Pointer(domain)), uintptr(unsafe.Pointer(secret)),
		logonNetwork, providerDefault, uintptr(unsafe.Pointer(&token))); ok == 0 {
		t.Fatalf("log on the other account: %v", err)
	}
	t.Cleanup(func() { token.Close() })
	return token
}

// bindOwnerAs dials the pipe as token's account (impersonated on this thread for the dial) and sends bind-owner.
func bindOwnerAs(t *testing.T, pipe string, token windows.Token) Response {
	t.Helper()
	runtime.LockOSThread()
	if ok, _, err := impersonateLoggedOnUser.Call(uintptr(token)); ok == 0 {
		runtime.UnlockOSThread()
		t.Fatalf("impersonate: %v", err)
	}
	conn, dialErr := winio.DialPipeAccessImpLevel(context.Background(), pipe, clientAccess, winio.PipeImpLevelIdentification)
	if err := windows.RevertToSelf(); err != nil {
		t.Fatalf("revert: %v", err) // the thread stays locked: it must not run anything else as the other account
	}
	runtime.UnlockOSThread()
	if dialErr != nil {
		t.Fatalf("dial as the other account: %v", dialErr)
	}
	defer conn.Close()
	if err := writeMessage(conn, Request{Op: OpBindOwner, Args: validArgs(OpBindOwner)}); err != nil {
		t.Fatal(err)
	}
	var response Response
	if err := readMessage(conn, &response, MaxMessage); err != nil {
		t.Fatal(fmt.Errorf("read the answer: %w", err))
	}
	return response
}
