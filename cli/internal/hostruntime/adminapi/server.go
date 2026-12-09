package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// ErrNotRoot is what a user-mode paperboatd (no root, usermode.Enabled) answers for a root-only feature. Serve
// reports it with Code "unavailable".
var ErrNotRoot = errors.New("unavailable: the service does not run as root")

// ErrTrustPending: the browser certificate trust waits for the person at the computer (macOS dialog). The supervisor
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
)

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

// opTimeout is the handler deadline per operation. update-now waits for the host child to go idle (P7 bounds the
// work at 15 minutes); uninstall, reset and set-user stop and start children.
func opTimeout(op Op) time.Duration {
	switch op {
	case OpStatus, OpUpdateState:
		return 10 * time.Second
	case OpUpdateNow, OpUpdateFrom:
		return 17 * time.Minute
	case OpRecipeBind:
		return RecipeEnrollLimit + 2*time.Minute // the recipe session and binding around the host child's enroll
	case OpUninstall, OpReset, OpSetUser, OpRepair:
		return 5 * time.Minute
	default:
		return 2 * time.Minute
	}
}

// connRole is the caller's role from kernel credentials (peer_unix.go, pipe_windows.go). Tests replace it with a
// fake peer. It runs before a single byte of the request is read.
var connRole = platformConnRole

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
	role, err := connRole(conn)
	if err != nil {
		return
	}
	// Only the login user and administrators may send a large request (the signed CA set), a few at a time; any
	// other peer, which may open many pipe instances, is held to the small limit before its role is even checked.
	limit := maxSmallMessage
	if role == RoleUser || role == RoleAdmin {
		select {
		case largeRequests <- struct{}{}:
			defer func() { <-largeRequests }()
			limit = MaxMessage
		case <-ctx.Done():
			return
		case <-time.After(readTimeout):
		}
	}
	request, err := readRequest(conn, limit)
	var response Response
	if err != nil {
		response = Response{Code: CodeBadRequest, Error: err.Error()}
	} else {
		response = handle(ctx, role, request, sup, ops)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_ = writeMessage(conn, response)
}

var errTooLarge = errors.New("the request is larger than the admin socket accepts")

// maxSmallMessage bounds a request from a peer that is neither the login user nor an administrator. largeRequests
// bounds how many MaxMessage requests are read at once.
const maxSmallMessage = 64 << 10

var largeRequests = make(chan struct{}, 4)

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
	case OpStatus, OpUpdateState, OpKeepAwake, OpSSHAuthorizedKeys, OpUpdateSettings:
		return true
	}
	return false
}

func handle(ctx context.Context, role Role, request Request, sup Supervisor, ops chan struct{}) Response {
	need, known := Required[request.Op]
	if !known {
		return Response{Code: CodeUnknownOp, Error: "unknown admin operation " + quoteOp(request.Op)}
	}
	if !Allowed(request.Op, role) {
		return Response{Code: CodeRoleRequired, Error: roleMessage(need), RoleRequired: need, LoginUser: sup.LoginUser()}
	}
	opCtx, cancel := context.WithTimeout(ctx, opTimeout(request.Op))
	defer cancel()
	type outcome struct {
		result json.RawMessage
		err    error
	}
	if !concurrent(request.Op) {
		select {
		case ops <- struct{}{}:
		case <-opCtx.Done():
			return Response{Code: CodeFailed, Error: "the Paperboat service is busy with another change; retry in a moment"}
		}
	}
	done := make(chan outcome, 1)
	go func() {
		if !concurrent(request.Op) {
			defer func() { <-ops }()
		}
		result, err := dispatch(opCtx, request, sup)
		done <- outcome{result, err}
	}()
	select {
	case out := <-done:
		if out.err != nil {
			return errorResponse(out.err)
		}
		return Response{OK: true, Result: out.result}
	case <-opCtx.Done():
		return Response{Code: CodeFailed, Error: "the Paperboat service did not finish " + string(request.Op) + " in time; it may still be working, so check pb service status before you retry"}
	}
}

func dispatch(ctx context.Context, request Request, sup Supervisor) (json.RawMessage, error) {
	switch request.Op {
	case OpStatus:
		return json.Marshal(sup.Status(ctx))
	case OpOnline:
		return nil, sup.SetOnline(ctx, true)
	case OpOffline:
		return nil, sup.SetOnline(ctx, false)
	case OpRestartHost:
		return nil, sup.RestartHost(ctx)
	case OpReset:
		var args ResetArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.Reset(ctx, args)
	case OpRepair:
		return nil, sup.Repair(ctx)
	case OpUpdateNow:
		return sup.UpdateNow(ctx)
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
		return nil, sup.RecipeBind(ctx, args)
	case OpRecipeRemove:
		return nil, sup.RecipeRemove(ctx)
	case OpSetChannel:
		var args SetChannelArgs
		if err := decodeArgs(request.Args, &args); err != nil {
			return nil, err
		}
		if args.Channel != "stable" && args.Channel != "beta" {
			return nil, badRequest("the update channel must be stable or beta")
		}
		return nil, sup.SetChannel(ctx, args)
	case OpKeepAwake:
		var args KeepAwakeArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.KeepAwake(ctx, args)
	case OpSSHAuthorizedKeys:
		var args SSHAuthorizedKeysArgs
		if err := decodeValidated(request.Args, &args); err != nil {
			return nil, err
		}
		return nil, sup.SSHAuthorizedKeys(ctx, args)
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
	switch {
	case errors.As(err, &bad):
		return Response{Code: CodeBadRequest, Error: bad.message}
	case errors.Is(err, statedir.ErrNotInstalled):
		return Response{Code: CodeNotInstalled, Error: statedir.ErrNotInstalled.Error()}
	case errors.Is(err, ErrNotRoot):
		return Response{Code: CodeUnavailable, Error: ErrNotRoot.Error()}
	case errors.Is(err, ErrTrustPending):
		return Response{Code: CodeTrustPending, Error: ErrTrustPending.Error()}
	default:
		return Response{Code: CodeFailed, Error: err.Error()}
	}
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
