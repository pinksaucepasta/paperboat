package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// covR2HomeCAPI serves the team and invitation list endpoints of the fake
// backend and records every request URI it receives.
type covR2HomeCAPI struct {
	mu          sync.Mutex
	teams       []api.Team
	invitations []api.TeamInvitation
	members     []api.TeamMember
	failTeams   bool
	paths       []string
}

func (f *covR2HomeCAPI) client(t *testing.T) *api.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		teams, invitations, failTeams := f.teams, f.invitations, f.failTeams
		f.mu.Unlock()
		isInvitations := r.URL.Path == "/v1/team-invitations" ||
			(strings.HasPrefix(r.URL.Path, "/v1/teams/") && strings.HasSuffix(r.URL.Path, "/invitations"))
		switch {
		case r.URL.Path == "/v1/teams":
			if failTeams {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": teams})
		case strings.HasSuffix(r.URL.Path, "/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": f.members, "total": len(f.members)}})
		case isInvitations:
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 {
				limit = 200
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			items := invitations
			if items == nil {
				items = []api.TeamInvitation{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"items":      items,
				"pagination": map[string]any{"limit": limit, "offset": offset, "total": len(items), "next_offset": nil},
			}})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
}

func (f *covR2HomeCAPI) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

// pathNames is the recorded request paths without their query strings.
func (f *covR2HomeCAPI) pathNames() []string {
	recorded := f.recorded()
	names := make([]string, 0, len(recorded))
	for _, path := range recorded {
		names = append(names, strings.SplitN(path, "?", 2)[0])
	}
	return names
}

func (f *covR2HomeCAPI) countPrefix(prefix string) int {
	count := 0
	for _, path := range f.recorded() {
		if strings.HasPrefix(path, prefix) {
			count++
		}
	}
	return count
}
