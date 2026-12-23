package api

import (
	"context"
	"net/http"
	"net/url"
)

// PrivateName is what the server knows about a name under a workspace's private domain.
type PrivateName struct {
	PrivateDomain    bool `json:"private_domain"`     // one label under a private domain verified there
	PointsToComputer bool `json:"points_to_computer"` // public DNS answers it with the computer's own address only
}

func CheckPrivateName(ctx context.Context, do func(context.Context, string, string, any, any) error, name string) (PrivateName, error) {
	var out PrivateName
	err := do(ctx, http.MethodGet, "/v1/private-names/"+url.PathEscape(name), nil, &out)
	return out, err
}
