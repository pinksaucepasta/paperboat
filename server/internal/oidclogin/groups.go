package oidclogin

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	maxGroups    = 1000 // of one person
	maxGroupName = 256
)

// Groups are the groups a provider says the person is in.
type Groups struct {
	Names []string
	// Sent is false when there was no groups claim, which most providers leave out for somebody in no group.
	Sent bool
	// Problem is why the groups are not known, for an admin: then they mean nothing, not that there are none.
	Problem string
	// LeftOut: the provider said that it left the list out, or it was too long.
	LeftOut bool
}

// TestedGroups is what a provider sent in a test sign-in.
type TestedGroups struct {
	At time.Time `json:"at"`
	// Sent is false when there was no groups claim.
	Sent  bool     `json:"sent"`
	Names []string `json:"names"`
}

type groupClaims struct {
	Groups json.RawMessage `json:"groups"`
	// Entra leaves the list out for somebody in very many groups and says so with one of these.
	ClaimNames map[string]string `json:"_claim_names"`
	HasGroups  any               `json:"hasgroups"`
}

// GroupName is whether name can be a group's.
func GroupName(name string) bool {
	return name != "" && len([]rune(name)) <= maxGroupName && strings.TrimSpace(name) == name && !strings.ContainsFunc(name, unicode.IsControl)
}

func (c groupClaims) read() Groups {
	if _, left := c.ClaimNames["groups"]; left || c.HasGroups != nil && c.HasGroups != false {
		return Groups{Sent: true, Problem: "Somebody is in too many groups for the provider to list them. Send only the groups assigned to the app.", LeftOut: true}
	}
	if len(c.Groups) == 0 || string(c.Groups) == "null" {
		return Groups{}
	}
	var names []string
	var one string
	if json.Unmarshal(c.Groups, &names) != nil {
		if json.Unmarshal(c.Groups, &one) != nil {
			return Groups{Sent: true, Problem: "The provider’s groups claim is not a list of names."}
		}
		if one != "" {
			names = []string{one}
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool { return !GroupName(name) })
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > maxGroups {
		return Groups{Sent: true, Problem: "Somebody is in more than 1,000 groups. Send only the groups assigned to the app.", LeftOut: true}
	}
	return Groups{Names: names, Sent: true}
}

// readGroups takes the groups of the ID token, and asks the provider's user information where that has none.
func readGroups(ctx context.Context, found *oidc.Provider, token *oauth2.Token, subject string, said groupClaims) Groups {
	out := said.read()
	if out.Sent || found.UserInfoEndpoint() == "" {
		return out
	}
	info, err := found.UserInfo(ctx, oauth2.StaticTokenSource(token))
	var more groupClaims
	if err == nil && info.Subject == subject {
		err = info.Claims(&more)
	}
	if err != nil || info.Subject != subject {
		slog.WarnContext(ctx, "a provider's user information was not read for groups", "error", err)
		return Groups{Problem: "The provider did not answer when asked for somebody’s groups."}
	}
	return more.read()
}

// groupsScope is whether the provider knows the scope that some want for the groups claim; others refuse an unknown one.
func groupsScope(found *oidc.Provider) bool {
	var said struct {
		Scopes []string `json:"scopes_supported"`
	}
	return found.Claims(&said) == nil && slices.Contains(said.Scopes, "groups")
}
