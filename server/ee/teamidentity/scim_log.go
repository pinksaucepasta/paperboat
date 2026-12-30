package teamidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// answered keeps the status of an answer, and its text when it is a refusal.
type answered struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (a *answered) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *answered) Write(raw []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.status >= 400 && a.body.Len() < 4096 {
		a.body.Write(raw[:min(len(raw), 4096)])
	}
	return a.ResponseWriter.Write(raw)
}

func (a *answered) detail() string {
	var said struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(a.body.Bytes(), &said) != nil || said.Detail == "" {
		return http.StatusText(a.status)
	}
	return said.Detail
}

// serveSCIM answers a request of the team's provider and keeps what it was. What a provider only reads is kept when it is
// refused: some ask every few minutes.
func (s *Service) serveSCIM(w http.ResponseWriter, r *http.Request, team string, body []byte, next http.Handler) {
	kind, id := scimTarget(r.URL.Path)
	subject, _ := s.scimNamed(r.Context(), team, kind, id)
	out := &answered{ResponseWriter: w}
	next.ServeHTTP(out, r)
	ok := out.status < 400
	if r.Method == http.MethodGet && ok {
		return
	}
	verb := map[string]string{http.MethodPost: "created", http.MethodPut: "changed", http.MethodPatch: "changed", http.MethodDelete: "removed"}[r.Method]
	if verb == "" {
		verb = "read"
	}
	if subject == "" && r.Method == http.MethodPost {
		var said struct {
			UserName    string `json:"userName"`
			DisplayName string `json:"displayName"`
		}
		_ = json.Unmarshal(body, &said)
		if subject = said.UserName; subject == "" || kind == "group" {
			subject = said.DisplayName
		}
	}
	if ok && kind == "user" && verb == "changed" {
		if now, active := s.scimNamed(r.Context(), team, kind, id); now != "" {
			if subject = now; !active {
				verb = "deactivated"
			}
		}
	}
	if subject == "" {
		subject = id
	}
	answer := ""
	if !ok {
		answer = out.detail()
	}
	s.logEntry(r.Context(), team, logDirectory, kind+"_"+verb, subject, ok, answer)
}

// scimTarget is what a path below scimPath is about.
func scimTarget(path string) (kind, id string) {
	kind, id, _ = strings.Cut(strings.Trim(strings.TrimPrefix(path, scimPath), "/"), "/")
	switch strings.ToLower(kind) {
	case "users":
		return "user", id
	case "groups":
		return "group", id
	}
	return "other", kind
}

// scimNamed is the name of what is stored here, or empty.
func (s *Service) scimNamed(ctx context.Context, team, kind, id string) (name string, active bool) {
	query := map[string]string{"user": `SELECT user_name,active FROM paperboat.team_scim_users WHERE team_id=$1 AND id=$2`,
		"group": `SELECT name,true FROM paperboat.team_scim_groups WHERE team_id=$1 AND id=$2`}[kind]
	if id == "" || query == "" || strings.ContainsRune(id, 0) {
		return "", false
	}
	_ = s.db.Pool().QueryRow(ctx, query, team, id).Scan(&name, &active) // without a name the entry has the id
	return name, active
}
