package recordings

import "context"

type requestContextKey struct{}

// WithRequest asks the owner to record the command or shell this context starts, as the recording controller decided.
// It travels beside the start's own request, never in it: a start is idempotent on its request, and a replayed start
// records nothing.
func WithRequest(ctx context.Context, request *StartRequest) context.Context {
	if request == nil {
		return ctx
	}
	return context.WithValue(ctx, requestContextKey{}, request)
}

// RequestFrom is the request WithRequest put into ctx, or nil.
func RequestFrom(ctx context.Context) *StartRequest {
	request, _ := ctx.Value(requestContextKey{}).(*StartRequest)
	return request
}
