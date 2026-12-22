//go:build windows

package adminapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// clientAccess is what an admin client asks for and what Authenticated Users are granted: read and write data,
// read attributes (winio reads the pipe info), read the descriptor (the client checks who serves the pipe) and
// synchronize. It deliberately leaves out FILE_CREATE_PIPE_INSTANCE (FILE_APPEND_DATA, part of GENERIC_WRITE), so
// no ordinary account can add an instance of this pipe and answer other clients in the service's place.
const clientAccess = windows.FILE_READ_DATA | windows.FILE_WRITE_DATA | windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL | windows.SYNCHRONIZE

// pipeSDDL: owned by SYSTEM; SYSTEM and Administrators full; Authenticated Users connect (clientAccess) only.
// pipeBuffer is each instance's kernel buffer. A byte-mode pipe streams larger messages (up to MaxMessage) through it,
// so a rare multi-MiB CA set never reserves that much nonpaged pool per pipe instance.
const pipeBuffer = 64<<10 + 4096

var pipeSDDL = fmt.Sprintf("O:SYG:SYD:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x%x;;;AU)", clientAccess)

// ListenPipe creates statedir.AdminPipe() for paperboatd (LocalSystem). winio creates the first instance with
// FILE_CREATE (the NT form of FILE_FLAG_FIRST_PIPE_INSTANCE): it fails when anyone already holds the name, and the
// listener keeps that first handle for its lifetime. Every connection's role comes from the client's token
// (platformConnPeer).
func ListenPipe() (net.Listener, error) { return listenPipe(statedir.AdminPipe()) }

func listenPipe(name string) (net.Listener, error) {
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{
		SecurityDescriptor: pipeSDDL,
		InputBufferSize:    pipeBuffer,
		OutputBufferSize:   pipeBuffer,
	})
	if err != nil {
		// Someone else holding the name is a squat or a second service: never serve beside it.
		return nil, fmt.Errorf("create the Paperboat admin pipe %s (another process may already hold the name): %w", name, err)
	}
	return listener, nil
}

var (
	systemSID         = mustWellKnownSID(windows.WinLocalSystemSid)
	administratorsSID = mustWellKnownSID(windows.WinBuiltinAdministratorsSid)
	authenticatedSID  = mustWellKnownSID(windows.WinAuthenticatedUserSid)
)

func mustWellKnownSID(kind windows.WELL_KNOWN_SID_TYPE) *windows.SID {
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		panic(err)
	}
	return sid
}

// installSID is the recorded login user's SID; a variable so tests use a fake record.
var installSID = func() (string, error) {
	record, err := statedir.ReadInstall()
	if err != nil {
		return "", err
	}
	return record.SID, nil
}

// clientIdentity is what the role decision needs from the client's token.
type clientIdentity struct {
	SID           string
	Administrator bool // CheckTokenMembership(Administrators): false for a token that is not elevated
}

// roleForClient also reports whether the client is the recorded login user itself, from the same read of the record.
func roleForClient(identity clientIdentity) (role Role, loginUser bool) {
	recorded, err := installSID()
	loginUser = err == nil && recorded != "" && identity.SID == recorded
	switch {
	case identity.SID == systemSID.String() || identity.Administrator:
		return RoleAdmin, loginUser
	case loginUser:
		return RoleUser, true
	}
	return RoleOther, false
}

// writeWithFile: only a Mac hands sockets over.
func writeWithFile(net.Conn, Response) error { return ErrNotRoot }

func platformConnPeer(conn net.Conn) (peer, error) {
	identity, err := pipeClientIdentity(conn)
	if err != nil {
		return nil, err
	}
	return func() caller {
		role, loginUser := roleForClient(identity)
		return caller{role: role, loginUser: loginUser}
	}, nil
}

var impersonateNamedPipeClient = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

// pipeClientIdentity reads the client's token by impersonating it (clients dial at identification level, which
// allows querying but not acting as them) on a locked OS thread, and reverts before returning.
func pipeClientIdentity(conn net.Conn) (identity clientIdentity, resultErr error) {
	withHandle, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return clientIdentity{}, errors.New("admin pipe connection has no handle")
	}
	pipe := windows.Handle(withHandle.Fd())
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(pipe, &pid); err != nil || pid == 0 {
		return clientIdentity{}, errors.Join(errors.New("admin pipe client has no process"), err)
	}
	runtime.LockOSThread()
	reverted := true
	defer func() {
		if reverted {
			runtime.UnlockOSThread()
		}
	}()
	if result, _, callErr := impersonateNamedPipeClient.Call(uintptr(pipe)); result == 0 {
		return clientIdentity{}, errors.Join(errors.New("impersonate the admin pipe client"), callErr)
	}
	defer func() {
		// A thread left impersonating would run unrelated work as the client: never unlock it (the runtime then
		// ends this goroutine's thread with it) and drop the connection.
		if err := windows.RevertToSelf(); err != nil {
			reverted = false
			resultErr = errors.Join(errors.New("revert admin pipe impersonation"), err)
			identity = clientIdentity{}
		}
	}()
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token); err != nil {
		return clientIdentity{}, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return clientIdentity{}, errors.Join(errors.New("read the admin pipe client's account"), err)
	}
	identity = clientIdentity{SID: user.User.Sid.String()}
	// CheckTokenMembership ignores deny-only groups, so a filtered (not elevated) administrator is not a member.
	if member, err := token.IsMember(administratorsSID); err == nil && member {
		identity.Administrator = true
	}
	return identity, nil
}

// dialAdmin connects at identification level with clientAccess and refuses a pipe that SYSTEM or Administrators
// did not create or whose DACL lets another account serve it (create instances).
var dialAdmin = func(ctx context.Context) (net.Conn, error) {
	conn, err := winio.DialPipeAccessImpLevel(ctx, statedir.AdminPipe(), clientAccess, winio.PipeImpLevelIdentification)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, errors.Join(ErrUnavailable, err)
		}
		return nil, err
	}
	if err := verifyAdminPipe(conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if err := verifyServerProcess(conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
}

// verifyServerProcess checks that the process serving the pipe runs as SYSTEM (Fable B11). An unelevated client
// usually may not open a SYSTEM process's token; then the descriptor check (owner SYSTEM/Administrators, exclusive
// DACL, first instance) is what proves the server, since no ordinary account can create such a pipe.
func verifyServerProcess(conn net.Conn) error {
	withHandle, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("admin pipe connection has no handle")
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(withHandle.Fd()), &pid); err != nil || pid == 0 {
		return errors.Join(errors.New("refusing the admin pipe: its server process is unknown"), err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("refusing the admin pipe: open its server process: %w", err)
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil
		}
		return fmt.Errorf("refusing the admin pipe: read its server's token: %w", err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return errors.Join(errors.New("refusing the admin pipe: its server has no account"), err)
	}
	if !user.User.Sid.Equals(systemSID) {
		return fmt.Errorf("refusing the admin pipe: it is served by %s, not by the Paperboat service", user.User.Sid)
	}
	return nil
}

func verifyAdminPipe(conn net.Conn) error {
	withHandle, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("admin pipe connection has no handle")
	}
	descriptor, err := windows.GetSecurityInfo(windows.Handle(withHandle.Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the admin pipe's security descriptor: %w", err)
	}
	return checkAdminPipeDescriptor(descriptor)
}

// checkAdminPipeDescriptor accepts only a pipe owned by SYSTEM or Administrators whose DACL grants full access to
// no one but SYSTEM and Administrators and at most clientAccess to Authenticated Users.
func checkAdminPipeDescriptor(descriptor *windows.SECURITY_DESCRIPTOR) error {
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || !owner.IsValid() {
		return errors.Join(errors.New("the admin pipe has no valid owner"), err)
	}
	if !owner.Equals(systemSID) && !owner.Equals(administratorsSID) {
		return fmt.Errorf("refusing the admin pipe: it is owned by %s, not by the Paperboat service", owner)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		return errors.Join(errors.New("refusing the admin pipe: it has no DACL"), err)
	}
	for index := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, index, &ace); err != nil {
			return fmt.Errorf("read the admin pipe DACL: %w", err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return fmt.Errorf("refusing the admin pipe: unexpected DACL entry type %d", ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		switch {
		case sid.Equals(systemSID), sid.Equals(administratorsSID):
		case sid.Equals(authenticatedSID) && uint32(ace.Mask)&^uint32(clientAccess) == 0:
		default:
			return fmt.Errorf("refusing the admin pipe: it grants %s access that could serve it", sid)
		}
	}
	return nil
}
