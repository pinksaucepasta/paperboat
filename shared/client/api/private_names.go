package api

import (
	"context"
	"net/http"
	"net/url"
)

// CheckPrivateName reports whether name is under a private domain the server verified and public DNS answers it with the
// computer's own address only.
func CheckPrivateName(ctx context.Context, do func(context.Context, string, string, any, any) error, name string) (bool, error) {
	var out struct {
		PointsToComputer bool `json:"points_to_computer"`
	}
	err := do(ctx, http.MethodGet, "/v1/private-names/"+url.PathEscape(name), nil, &out)
	return out.PointsToComputer, err
}
