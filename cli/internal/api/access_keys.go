package api

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// AccessKey lets a script open one web tunnel or preview that is not open to anyone.
type AccessKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	Stopped    bool       `json:"stopped,omitempty"` // its creator can no longer manage the link
}

// CreatedAccessKey carries the secret, which the server sends once.
type CreatedAccessKey struct {
	AccessKey
	Secret string `json:"secret"`
}

var accessKeySecret = regexp.MustCompile(`^pbk_[A-Za-z0-9_-]{16,128}$`)

// AccessKeys lists a link's keys; kind is "tunnels" or "previews".
func (c *Client) AccessKeys(ctx context.Context, kind, id string) ([]AccessKey, error) {
	var out struct {
		Items []AccessKey `json:"items"`
	}
	if err := c.doTunnelRequest(ctx, http.MethodGet, accessKeysPath(kind, id), nil, &out, nil, nil); err != nil {
		return nil, err
	}
	for _, key := range out.Items {
		if !validAccessKey(key) {
			return nil, ErrUnsafeTunnelResponse
		}
	}
	return out.Items, nil
}

func (c *Client) CreateAccessKey(ctx context.Context, kind, id, name string) (CreatedAccessKey, error) {
	var out CreatedAccessKey
	err := c.doTunnelRequest(ctx, http.MethodPost, accessKeysPath(kind, id), map[string]string{"name": name}, &out, nil, nil)
	if err == nil && (!validAccessKey(out.AccessKey) || !accessKeySecret.MatchString(out.Secret)) {
		err = ErrUnsafeTunnelResponse
	}
	return out, err
}

func (c *Client) DeleteAccessKey(ctx context.Context, kind, id, key string) error {
	return c.doTunnelRequest(ctx, http.MethodDelete, accessKeysPath(kind, id)+"/"+url.PathEscape(key), nil, nil, nil, nil)
}

func accessKeysPath(kind, id string) string {
	return "/v1/" + kind + "/" + url.PathEscape(id) + "/access-keys"
}

func validAccessKey(key AccessKey) bool {
	return key.ID != "" && len(key.ID) <= 128 && !containsTunnelControl(key.ID) && key.Name != "" && len(key.Name) <= 256 && !containsTunnelControl(key.Name)
}
