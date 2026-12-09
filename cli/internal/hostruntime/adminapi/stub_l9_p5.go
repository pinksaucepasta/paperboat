package adminapi

import "context"

// Call is P4's (origin/l9/p4 adminapi/client.go). Stub so P5 compiles; removed at integration.
func Call(ctx context.Context, request Request) (Response, error) { return Response{}, ErrUnavailable }
