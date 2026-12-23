package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Levels of a token permission: change includes read; an area a token does not name is closed to it.
const (
	TokenRead   = "read"
	TokenChange = "change"
)

// TokenAreas are the parts of a workspace a limited API token can be given, in display order. Logs can only be read.
var TokenAreas = []string{"machines", "tunnels", "recipes", "config_sync", "env", "access_policy", "members", "logs", "regions_domains"}

// TokenPermissions is a limited API token's level by area. They open what the token's person may do there and nothing
// else: each request is decided on that person's rights at that moment.
type TokenPermissions map[string]string

// Allow reports whether the permissions cover reading, or changing, area.
func (p TokenPermissions) Allow(area string, change bool) bool {
	return p[area] == TokenChange || !change && p[area] == TokenRead
}

// ParseTokenPermissions checks an {area: "read"|"change"} object. Absent or null is none.
func ParseTokenPermissions(raw json.RawMessage) (TokenPermissions, error) {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var p TokenPermissions
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf(`permissions are an object like {"machines": "read"}`)
	}
	for area, level := range p {
		switch {
		case !slices.Contains(TokenAreas, area):
			return nil, fmt.Errorf("unknown permission %q; use %s", area, strings.Join(TokenAreas, ", "))
		case level != TokenRead && level != TokenChange:
			return nil, fmt.Errorf("%s is read or change", area)
		case area == "logs" && level == TokenChange:
			return nil, fmt.Errorf("logs can only be read")
		}
	}
	return p, nil
}
