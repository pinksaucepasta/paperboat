package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/jsonfile"
	"github.com/tailscale/hujson"
)

// Repository is a config sync repository the workspace connected (a team its own, a person theirs): config_sync names it.
type Repository struct {
	ID   string
	Name string
	// ServerReads: the team's own connection reads it, so config sync can start without the machine's owner ("start").
	ServerReads bool
	// Gone: no longer connected, but the stored file names it. The rule stays and gives nobody anything, also when
	// another repository gets the name.
	Gone bool
}

// RepositoryRef splits a config_sync repository of a stored file ("#<id> <name>"); id is empty when no connected
// repository had the name.
func RepositoryRef(stored string) (id, name string) {
	rest, ok := strings.CutPrefix(stored, "#")
	if !ok {
		return "", stored
	}
	id, name, _ = strings.Cut(rest, " ")
	return id, name
}

// StoredRepositories are the repositories a stored file names by ID.
func StoredRepositories(src []byte) (out []Repository) {
	_, _ = rewriteRepositories(src, func(s string) string {
		if id, name := RepositoryRef(s); id != "" {
			out = append(out, Repository{ID: id, Name: name})
		}
		return s
	})
	return out
}

// repository finds a connected repository by the name a file uses.
func (x *index) repository(name string) (r Repository, ok, several bool) {
	at, several := configsync.Named(name, x.repositoryNames)
	if at < 0 {
		return Repository{}, false, false
	}
	return x.repositories[at], !several, several
}

// goneRepository is the one the stored file goes on naming after it was disconnected.
func (x *index) goneRepository(name string) (Repository, bool) {
	for _, r := range x.inv.Repositories {
		if r.Gone && strings.EqualFold(r.Name, name) {
			return r, true
		}
	}
	return Repository{}, false
}

func (x *index) internalRepository(s string) string {
	if strings.HasPrefix(s, "#") {
		return s
	}
	r, ok, several := x.repository(s)
	if !ok && !several {
		r, ok = x.goneRepository(s)
	}
	if !ok {
		return s
	}
	return "#" + r.ID + " " + r.Name
}

// externalRepository is the repository's name now. One that is gone keeps its last name; when another has that name by
// now the file shows the stored form, so that nobody saves the other one by accident.
func (x *index) externalRepository(s string) string {
	id, name := RepositoryRef(s)
	if id == "" {
		return s
	}
	for _, r := range x.repositories {
		if r.ID == id {
			return r.Name
		}
	}
	if _, ok, several := x.repository(name); ok || several {
		return s
	}
	return name
}

// checkRepositories refuses a file somebody saves whose config_sync names no connected repository, or starts config sync
// from one only its machines can read. A stored file is not asked: what was disconnected since stays in it.
func checkRepositories(c *collector, d Document, x *index) {
	for i, rule := range d.ConfigSync {
		path := pointer("/config_sync", i, "repository")
		if strings.TrimSpace(rule.Repository) == "" {
			continue // Compile says so
		}
		if strings.HasPrefix(rule.Repository, "#") {
			id, name := RepositoryRef(rule.Repository)
			if !slices.ContainsFunc(x.inv.Repositories, func(r Repository) bool { return r.Gone && r.ID == id }) {
				c.add(path, "unknown_repository", "repository is the name of a connected repository, like \"repository\": \"acme/config\", not an ID")
				continue
			}
			c.add(path, "unknown_repository", "the repository %q this rule named was disconnected, and another one has its name now; write \"repository\": %q to use that one", name, name)
			continue
		}
		r, ok, several := x.repository(rule.Repository)
		if !ok && !several {
			r, ok = x.goneRepository(rule.Repository)
		}
		where := "connect it with `pb config repository connect` or in the console on Config sync"
		if x.inv.Team {
			where = "an owner or admin connects it for the team in the console on Config sync, or with `pb config repository connect --workspace <team>`"
		}
		switch {
		case several:
			c.add(path, "unknown_repository", "more than one connected repository is called %q; write its whole name, like \"acme/config\"", rule.Repository)
		case !ok && isAddress(rule.Repository):
			c.add(path, "unknown_repository", "repository is the name of a connected repository, like \"repository\": \"acme/config\", not its address; %s, then write its name", where)
		case !ok:
			c.add(path, "unknown_repository", "no connected repository is called %q; %s", rule.Repository, where)
		case rule.Start != "" && !r.ServerReads && !r.Gone:
			c.add(pointer("/config_sync", i, "start"), "invalid_start", "config sync starts by itself only from a GitHub repository the team connected: the machines read %q with credentials of their own, so each owner starts it with `pb config sync apply`", r.Name)
		}
	}
}

// checkConfigSyncTargets refuses a file somebody saves that gives one target two repositories: the second rule never applies.
func checkConfigSyncTargets(c *collector, src []byte, d Document) {
	first := map[string]string{}
	for i, rule := range d.ConfigSync {
		for j, target := range rule.Dst {
			path := pointer("/config_sync", i, "dst", j)
			if before, ok := first[target]; ok {
				line := 0
				if v, err := hujson.Parse(src); err == nil { // Parse read it above
					line, _, _ = jsonfile.Locate(src, v).Key(strings.Split(before, "/")[1:])
				}
				c.add(path, "duplicate_target", "line %d already chooses a repository for %s; one target has one config_sync rule, so remove one of the two", line, target)
				continue
			}
			first[target] = path
		}
	}
}

func isAddress(s string) bool {
	return strings.Contains(s, "://") || strings.HasPrefix(s, "/") || strings.Contains(s, "@") || strings.Contains(s, `:\`)
}

// rewriteRepositories passes every config_sync repository of a file to fn and writes what it returns.
func rewriteRepositories(src []byte, fn func(string) string) ([]byte, error) {
	v, err := hujson.Parse(src)
	if err != nil {
		return nil, err
	}
	changed := false
	eachMember(v, "config_sync", func(rules hujson.Value) {
		all, _ := rules.Value.(*hujson.Array)
		if all == nil {
			return
		}
		for _, rule := range all.Elements {
			o, _ := rule.Value.(*hujson.Object)
			if o == nil {
				continue
			}
			for i := range o.Members {
				if m := &o.Members[i]; literal(m.Name) == "repository" && literal(m.Value) != "" {
					if to := fn(literal(m.Value)); to != literal(m.Value) {
						m.Value.Value, changed = hujson.String(to), true
					}
				}
			}
		}
	})
	if !changed {
		return src, nil
	}
	return v.Pack(), nil
}
