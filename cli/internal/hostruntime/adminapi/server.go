package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// ErrNotRoot is what a user-mode paperboatd (no root, usermode.Enabled) answers for a root-only feature. Serve
// reports it with Code "unavailable".
var ErrNotRoot = errors.New("unavailable: the service does not run as root")

// ErrTrustPending means the browser certificate trust waits for the person at the computer (macOS dialog). The supervisor
// wraps machineguard.ErrTrustPending in it; the CLI reads CodeTrustPending.
var ErrTrustPending = errors.New("browser certificate trust is waiting for approval at this computer")

// Codes carried in Response.Code.
const (
	CodeRoleRequired = "role_required"
	CodeNotInstalled = "not_installed"
	CodeUnknownOp    = "unknown_op"
	CodeFailed       = "failed"
	CodeUnavailable  = "unavailable"
	CodeTrustPending = "trust_pending"
	CodeBadRequest   = "bad_request"
	// CodeOwnerUntrusted: the computer's login user has not signed in, so no account's managed-SSH CA sets are trusted.
	CodeOwnerUntrusted = "ssh_owner_untrusted"
	// CodeStateKept: the operation failed before it removed anything in user/, so the sign-in and state are as they were.
	CodeStateKept = "state_kept"
)

// ErrStateKept is CodeStateKept on both sides of the connection; the answer keeps the failed step's own message.
var ErrStateKept = errors.New("nothing of this computer's Paperboat sign-in or state was removed")

// ErrOwnerUntrusted is CodeOwnerUntrusted on both sides of the connection.
var ErrOwnerUntrusted = errors.New("SSH to this Windows machine needs its Paperboat user to sign in there once: " +
	"run `pb login` on that computer")

const (
	// readTimeout bounds reading the request: a client that connects and sends nothing holds no goroutine longer.
	readTimeout  = 10 * time.Second
	writeTimeout = 10 * time.Second
)

// maxConns bounds connections served at once; Accept waits for a free slot, so a flood of idle connections costs
// at most maxConns goroutines, each held for readTimeout unless its caller passed the role check.
const maxConns = 32

// RecipeEnrollLimit bounds the host child's recipe enrollment (sign-in, then setup with its runtime download);
// recipe-bind and pb pair pbr_ wait longer than it.
const RecipeEnrollLimit = 10 * time.Minute

// opTimeout is the handler deadline per operation. update-now waits for the host child to go idle (the work
// is bounded); uninstall, reset and set-user stop and start children.
func opTimeout(op Op) time.Duration {
	switch op {
	case OpStatus, OpUpdateState, OpFailures:
		return 10 * time.Second
	case OpUpdateNow, OpToServerVersion, OpJoinVersion, OpUpdateFrom:
		return 17 * time.Minute
	case OpRecipeBind:
		return RecipeEnrollLimit + 2*time.Minute // the recipe session and binding around the host child's enroll
	case OpUninstall, OpReset, OpSetUser, OpRepair:
		return 5 * time.Minute
	default:
		return 2 * time.Minute
	}
}

// connPeer is the caller from kernel credentials (listen_unix.go, pipe_windows.go). Tests replace it with a fake
// peer. It runs before a single byte of the request is read.
var connPeer = platformConnPeer

// caller is who sent a request: its role, whether it is the recorded login user itself, and its process (0: unknown).
type caller struct {
	role      Role
	loginUser bool
	pid       int
}

// peer answers the caller, read from the install record on each call: a request that waited for ops behind set-user is
// judged against the user set-user recorded.
type peer func() caller

// Serve answers admin requests on listener until ctx ends or Accept fails. Every connection carries one request
// and one response. The caller's role comes from the kernel, never from the request; the role check runs before
// sup is called.
func Serve(ctx context.Context, listener net.Listener, sup Supervisor) error {
	if listener == nil || sup == nil {
		return errors.New("adminapi: Serve needs a listener and a supervisor")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	slots := make(chan struct{}, maxConns)
	ops := make(chan struct{}, 1)
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		conn, err := listener.Accept()
		if err != nil {
			<-slots
			if ctx.Err() != nil {
				return nil
			}
			var temporary interface{ Temporary() bool }
			if errors.As(err, &temporary) && temporary.Temporary() {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(50 * time.Millisecond):
				}
				continue
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			serveConn(ctx, conn, sup, ops)
		}()
	}
}

func serveConn(ctx context.Context, conn net.Conn, sup Supervisor, ops chan struct{}) {
	defer conn.Close()
	// Identity first: an unverifiable peer is dropped without reading its request.
	who, err := connPeer(conn)
	if err != nil {
		return
	}
	role := who().role
	// Each role waits for its own slots: only the login user and administrators may send a large request (the signed
	// CA set), a few at a time and never in each other's way; any other peer, which may open many pipe instances, is
	// held to the small limit and to a bounded number of connections. A peer that gets no slot in time is told the
	// service is busy (it retries) rather than read at a smaller limit. A slot bounds reading only.
	slots, limit := requestSlots[role], MaxMessage
	if role != RoleUser && role != RoleAdmin {
		slots, limit = otherRequests, maxSmallMessage
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return
	case <-time.After(slotWait):
		_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		_ = writeMessage(conn, Response{Code: CodeUnavailable, Error: "the Paperboat service is busy; try again"})
		return
	}
	request, err := readRequest(conn, limit)
	<-slots
	var response Response
	if err != nil {
		response = Response{Code: CodeBadRequest, Error: err.Error()}
	} else {
		response = handle(ctx, who, request, sup, ops)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if response.file != nil {
		_ = writeWithFile(conn, response)
		_ = response.file.Close()
		return
	}
	_ = writeMessage(conn, response)
}

var errTooLarge = errors.New("the request is larger than the admin socket accepts")

// maxSmallMessage bounds a request from a peer that is neither the login user nor an administrator.
const maxSmallMessage = 64 << 10

// requestSlots bounds how many MaxMessage requests each role has read at once; otherRequests bounds the other peers.
var (
	slotWait      = readTimeout
	requestSlots  = map[Role]chan struct{}{RoleUser: make(chan struct{}, 2), RoleAdmin: make(chan struct{}, 2)}
	otherRequests = make(chan struct{}, 8)
)

func readRequest(conn net.Conn, limit int) (Request, error) {
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	var request Request
	if err := readMessage(conn, &request, limit); err != nil {
		return Request{}, err
	}
	return request, nil
}

// readMessage decodes exactly one JSON value of at most limit bytes. A longer message is refused whole, not
// truncated.
func readMessage(reader io.Reader, target any, limit int) error {
	decoder := json.NewDecoder(&limitedReader{reader: reader, remaining: limit})
	if err := decoder.Decode(target); err != nil {
		if errors.Is(err, errTooLarge) {
			return errTooLarge
		}
		return errors.New("the request is not one JSON object")
	}
	return nil
}

func writeMessage(writer io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > MaxMessage {
		return errTooLarge
	}
	_, err = writer.Write(append(data, '\n'))
	return err
}

// limitedReader fails with errTooLarge once more than remaining bytes were asked for, so the decoder cannot read
// an unbounded body.
type limitedReader struct {
	reader    io.Reader
	remaining int
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		return 0, errTooLarge
	}
	if len(p) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.reader.Read(p)
	l.remaining -= n
	return n, err
}

// concurrent reports the operations that may run beside others: reads and the login user's small settings. Every
// other operation holds ops until its handler returns, even after its caller was answered "not in time", so a reset
// never runs beside a set-user or an uninstall.
func concurrent(op Op) bool {
	switch op {
	case OpStatus, OpUpdateState, OpFailures, OpKeepAwake, OpSSHAuthorizedKeys, OpUpdateSettings, OpSetRoute, OpLANScan, OpLANOpen:
		return true
	}
	return false
}

func handle(ctx context.Context, who peer, request Request, sup Supervisor, ops chan struct{}) Response {
	if _, known := Required[request.Op]; !known {
		return Response{Code: CodeUnknownOp, Error: "unknown admin operation " + quoteOp(request.Op)}
	}
	if refused, ok := refusal(who, request.Op, sup); !ok {
		return refused
	}
	opCtx, cancel := context.WithTimeout(ctx, opTimeout(request.Op))
	defer cancel()
	type outcome struct {
		result json.RawMessage
		file   *os.File
		err    error
	}
	if !concurrent(request.Op) {
		select {
		case ops <- struct{}{}:
		case <-opCtx.Done():
			return Response{Code: CodeFailed, Error: "the Paperboat service is busy with another change; retry in a moment"}
		}
		if refused, ok := refusal(who, request.Op, sup); !ok {
			<-ops
			return refused
		}
	}
	done := make(chan outcome, 1)
	go func() {
		var out outcome
		if request.Op == OpLANOpen {
			out.result, out.file, out.err = lanOpen(request, sup)
		} else {
			out.result, out.err = dispatch(opCtx, request, sup)
		}
		if !concurrent(request.Op) {
			<-ops // freed before the answer: a caller's next change right after it never finds the lock held
		}
		done <- out
	}()
	select {
	case out := <-done:
		if out.err != nil {
			// A failed op may still carry what it could read (rootupdate.State beside a corrupt record).
			response := errorResponse(out.err)
			response.Result = out.result
			return response
		}
		return Response{OK: true, Result: out.result, file: out.file}
	case <-opCtx.Done():
		return Response{Code: CodeFailed, Error: "the Paperboat service did not finish " + string(request.Op) + " in time; it may still be working, so check pb daemon status before you retry"}
	}
}

// lanOpen opens the socket; an error the system gave travels as its number.
func lanOpen(request Request, sup Supervisor) (json.RawMessage, *os.File, error) {
	var args LANOpenArgs
	if err := decodeValidated(request.Args, &args); err != nil {
		return nil, nil, err
	}
	file, err := sup.LANOpen(args)
	var number syscall.Errno
	if errors.As(err, &number) {
		result, err := json.Marshal(LANOpened{Errno: int(number)})
		return result, nil, err
	}
	return nil, file, err
}

func dispatch(ctx context.Context, request Request, sup Supervisor) (json.RawMessage, error) {
	switch request.Op {
	case OpStatus:
		return json.Marshal(sup.Status(ctx))
	case OpFailures:
		answer, err := procdiag.Local(procdiag.ItemFailures)
		if err != nil {
			return nil, err
		}
		return json.Marshal(answer)
	case OpOnline:
		return nil, sup.SetOnline(ctx, true)
	case OpOffline:
		return nil, sup.SetOnline(ctx, false)
	case OpRestartHost:
		return nil, sup.RestartHost(ctx)
	case OpReset:
		return nil, sup.Reset(ctx)
	case OpRepair:
		return nil, sup.Repair(ctx)
	case OpUpdateNow:
		return sup.UpdateNow(ctx)
	case OpToServerVersion:
		var args ToServerVersionArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		if args.Agreed != "" && !releaseindex.IsVersion(args.Agreed) {
			return nil, badRequest("the agreed version is not a release")
		}
		return sup.ToServerVersion(ctx, args)
	case OpJoinVersion:
		var args JoinVersionArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		if !releaseindex.IsVersion(args.Version) {
			return nil, badRequest("the version is not a release")
		}
		return sup.JoinVersion(ctx, args)
	case OpUpdateState:
		return sup.UpdateState(ctx)
	case OpUninstall:
		return nil, sup.Uninstall(ctx)
	case OpSetUser:
		var args SetUserArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		if !validLoginName(args.User) {
			return nil, badRequest("the user name is not a valid account name")
		}
		return nil, sup.SetUser(ctx, args)
	case OpRecipeBind:
		var args RecipeBindArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		if args.Token == "" || len(args.Token) > 4<<10 {
			return nil, badRequest("the recipe token is missing or too long")
		}
		if args.Name != "" && !recipeenv.ValidName(args.Name) {
			return nil, badRequest("the machine name must be one line of at most 128 bytes")
		}
		bound, err := sup.RecipeBind(ctx, args)
		if err != nil {
			return nil, err
		}
		return json.Marshal(bound)
	case OpBindOwner:
		var args BindOwnerArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.BindOwner(ctx, args)
	case OpKeepAwake:
		var args KeepAwakeArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		observation, err := sup.KeepAwake(ctx, args)
		if err != nil {
			return nil, err
		}
		return json.Marshal(observation)
	case OpSSHAuthorizedKeys:
		var args SSHAuthorizedKeysArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.SSHAuthorizedKeys(ctx, args)
	case OpLANScan:
		var args LANScanArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		found, err := sup.LANScan(ctx, args)
		if err != nil {
			return nil, err
		}
		return json.Marshal(found)
	case OpTrust:
		if err := decodeArgs(request.Args, &struct{}{}); err != nil {
			return nil, err
		}
		return nil, sup.Trust(ctx)
	case OpUpdateFrom:
		var args UpdateFromArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return sup.UpdateFrom(ctx, args)
	case OpUpdateSettings:
		var args UpdateSettingsArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.UpdateSettings(ctx, args)
	case OpSetRoute:
		var args SetRouteArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.SetRoute(ctx, args)
	}
	return nil, badRequest("unknown admin operation")
}

// decodeValidated decodes args and runs their Validate before any supervisor call.
func decodeValidated(raw json.RawMessage, target interface{ Validate() error }) error {
	if err := decodeArgs(raw, target); err != nil {
		return err
	}
	if err := target.Validate(); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

type badRequestError struct{ message string }

func (e badRequestError) Error() string { return e.message }

func badRequest(message string) error { return badRequestError{message} }

func decodeArgs(raw json.RawMessage, target any) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return badRequest("the operation's arguments are not valid")
	}
	return nil
}

// validLoginName accepts a plain local account name (Unix: POSIX portable; Windows: DOMAIN\name or name). It only
// bounds the input; the supervisor resolves the account and refuses one that does not exist.
func validLoginName(name string) bool {
	if name == "" || len(name) > 256 || name[0] == '-' {
		return false
	}
	backslashes := 0
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-', r == '@', r == ' ':
		case r == '\\':
			backslashes++
		default:
			return false
		}
	}
	return backslashes <= 1
}

func errorResponse(err error) Response {
	var bad badRequestError
	var coded *Error
	switch {
	case errors.As(err, &coded):
		return Response{Code: coded.Code, Error: coded.Message}
	case errors.As(err, &bad):
		return Response{Code: CodeBadRequest, Error: bad.message}
	case errors.Is(err, statedir.ErrNotInstalled):
		return Response{Code: CodeNotInstalled, Error: statedir.ErrNotInstalled.Error()}
	case errors.Is(err, ErrNotRoot):
		return Response{Code: CodeUnavailable, Error: ErrNotRoot.Error()}
	case errors.Is(err, ErrTrustPending):
		return Response{Code: CodeTrustPending, Error: ErrTrustPending.Error()}
	case errors.Is(err, ErrOwnerUntrusted):
		return Response{Code: CodeOwnerUntrusted, Error: ErrOwnerUntrusted.Error()}
	case errors.Is(err, ErrStateKept):
		return Response{Code: CodeStateKept, Error: err.Error()}
	default:
		return Response{Code: CodeFailed, Error: err.Error()}
	}
}

// refusal checks who may run op now. bind-owner pins the account managed SSH trusts for the login
// user's sign-in, so only that user's own processes send it: another administrator is refused too.
// The local network operations are for the host worker alone, so no other program gets around macOS's
// permission through them.
func refusal(who peer, op Op, sup Supervisor) (Response, bool) {
	from := who()
	need := Required[op]
	if !Allowed(op, from.role) {
		return Response{Code: CodeRoleRequired, Error: roleMessage(need), RoleRequired: need, LoginUser: sup.LoginUser()}, false
	}
	if op == OpBindOwner && !from.loginUser {
		return Response{Code: CodeRoleRequired, RoleRequired: RoleUser, LoginUser: sup.LoginUser(),
			Error: "managed SSH follows the sign-in of this computer's Paperboat user: run pb login as that user, not elevated as another"}, false
	}
	if (op == OpLANScan || op == OpLANOpen) && !(from.loginUser && sup.HostWorker(from.pid)) {
		return Response{Code: CodeRoleRequired, RoleRequired: RoleUser, LoginUser: sup.LoginUser(),
			Error: "only this computer's Paperboat service may ask for this"}, false
	}
	return Response{}, true
}

func roleMessage(need Role) string {
	if need == RoleAdmin {
		return "this needs an administrator"
	}
	return "this needs the account Paperboat is used by on this computer"
}

func quoteOp(op Op) string {
	if len(op) > 64 {
		op = op[:64]
	}
	data, _ := json.Marshal(string(op))
	return string(data)
}
