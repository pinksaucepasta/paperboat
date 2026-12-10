package adminapi

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Error is a refusal or failure the service answered (any Code but role_required, which is *RoleError).
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return "the Paperboat service refused the request (" + e.Code + ")"
	}
	return e.Message
}

// Is lets callers test errors.Is(err, ErrNotRoot) / statedir.ErrNotInstalled style codes via ErrUnavailable.
func (e *Error) Is(target error) bool {
	return target == ErrNotRoot && e.Code == CodeUnavailable || target == ErrOwnerUntrusted && e.Code == CodeOwnerUntrusted ||
		target == ErrStateKept && e.Code == CodeStateKept
}

// callTimeout is the transport bound when ctx has no deadline; the server bounds each operation itself.
func callTimeout(op Op) time.Duration { return opTimeout(op) + 30*time.Second }

// Call sends one request to paperboatd and returns its answer. A service that is not running is ErrUnavailable;
// role_required is *RoleError (errors.Is ErrRoleRequired); any other refusal is *Error. The Response is returned
// in every case where one was read.
func Call(ctx context.Context, request Request) (Response, error) {
	if _, known := Required[request.Op]; !known {
		return Response{}, fmt.Errorf("unknown admin operation %q", request.Op)
	}
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout(request.Op))
		defer cancel()
	}
	conn, err := dialAdmin(ctx)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if err := writeMessage(conn, request); err != nil {
		return Response{}, errors.Join(errors.New("sending the request to the Paperboat service failed"), err, ctx.Err())
	}
	var response Response
	if err := readMessage(conn, &response, MaxMessage); err != nil {
		return Response{}, errors.Join(errors.New("the Paperboat service gave no answer"), err, ctx.Err())
	}
	return response, responseError(response)
}

func responseError(response Response) error {
	if response.OK {
		return nil
	}
	if response.Code == CodeRoleRequired {
		need := response.RoleRequired
		if need != RoleAdmin && need != RoleUser {
			need = RoleAdmin
		}
		return &RoleError{Need: need, LoginUser: response.LoginUser, Message: response.Error}
	}
	code := response.Code
	if code == "" {
		code = CodeFailed
	}
	return &Error{Code: code, Message: response.Error}
}
