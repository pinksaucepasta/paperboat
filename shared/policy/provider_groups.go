package policy

import (
	"slices"
	"strings"
)

// ProviderGroup is a group of the team's own identity provider. A file names it group:<name>@<domain>, with a verified domain
// of the team; who is in it is decided at the provider. The stored file keeps the provider's ID beside the name, so that a
// rename there changes the name in the file and never gives the rule to another group.
type ProviderGroup struct {
	ID, Name string
	// Accounts are its people in the team. Of one that is Gone they are the last there were.
	Accounts []string
	// Left are people who left the team while they were in it and whose machines the team still has (Inventory.Left).
	Left []string
	// Gone: the provider has it no more, but the stored file names it. An allow gives nobody anything then. A deny goes on
	// holding for the people last in it, so that a group deleted at the provider opens nothing.
	Gone bool
}

const (
	groupPrefix    = "group:"
	storedProvider = "group:#"
)

// isProviderGroup reports whether ref names a group of the provider: no group of the file can have an @ in its name.
func isProviderGroup(ref string) bool {
	return strings.HasPrefix(ref, groupPrefix) && strings.Contains(ref, "@")
}

// SignInGroup starts the ID of a group named at sign-in, which has only its name.
const SignInGroup = "in:"

// UnlistedGroup is the stored group of Inventory.Unlisted; no group of a file has such a name.
const UnlistedGroup = "unlisted:"

// providerIDs start the IDs of the provider's groups: sent by SCIM, read from Google, named at sign-in.
var providerIDs = []string{"scg_", "ggl_", SignInGroup}

// providerRef splits the stored form "group:#<id> <name>@<domain>"; id is empty for any other, also for a name that starts with #.
func providerRef(ref string) (id, text string) {
	rest, ok := strings.CutPrefix(ref, storedProvider)
	if !ok {
		return "", ""
	}
	id, text, ok = strings.Cut(rest, " ")
	if !ok || !slices.ContainsFunc(providerIDs, func(start string) bool { return strings.HasPrefix(id, start) }) {
		return "", ""
	}
	return id, text
}

func domainOf(ref string) string {
	return strings.ToLower(ref[strings.LastIndexByte(ref, '@')+1:])
}

// StoredProviderGroups are the provider's groups that a stored file names, each once, as if the provider had them no more.
func StoredProviderGroups(src []byte) (out []ProviderGroup) {
	eachProviderGroup(src, func(ref string) {
		id, text := providerRef(ref)
		if id != "" && !slices.ContainsFunc(out, func(g ProviderGroup) bool { return g.ID == id }) {
			out = append(out, ProviderGroup{ID: id, Name: text, Gone: true})
		}
	})
	return out
}

// ProviderGroupIDs are the groups of inv that these files name, stored or as people write them.
func (inv Inventory) ProviderGroupIDs(files ...string) (ids []string) {
	x := newIndex(inv)
	for _, src := range files {
		eachProviderGroup([]byte(src), func(ref string) {
			if g, ok := x.providerGroup(ref); ok && !slices.Contains(ids, g.ID) {
				ids = append(ids, g.ID)
			}
		})
	}
	return ids
}

// ProviderGroupNames are the provider's groups as a file names them.
func (inv Inventory) ProviderGroupNames() (out []string) {
	if len(inv.Domains) == 0 {
		return nil
	}
	x := newIndex(inv)
	for _, g := range inv.ProviderGroups {
		if !g.Gone {
			out = append(out, groupPrefix+x.groupText(g, inv.Domains[0]))
		}
	}
	return out
}

func eachProviderGroup(src []byte, fn func(ref string)) {
	_, _, _ = RewriteFunc(src, func(s string, _ bool) (string, bool) {
		if ref := strings.TrimPrefix(s, addedBy); isProviderGroup(ref) {
			fn(ref)
		}
		return s, true
	})
}

// providerGroup finds what ref names. The stored form always finds one: a group nobody knows is gone. A name that two groups
// share but for its capitals finds the one written the same way, or none.
func (x *index) providerGroup(ref string) (ProviderGroup, bool) {
	if id, text := providerRef(ref); id != "" {
		if at := slices.IndexFunc(x.inv.ProviderGroups, func(g ProviderGroup) bool { return g.ID == id }); at >= 0 {
			return x.inv.ProviderGroups[at], true
		}
		return ProviderGroup{ID: id, Name: text, Gone: true}, true
	}
	text := strings.TrimPrefix(ref, groupPrefix)
	name := text[:strings.LastIndexByte(text, '@')]
	for _, gone := range []bool{false, true} {
		for _, same := range []func(a, b string) bool{func(a, b string) bool { return a == b }, strings.EqualFold} {
			var found []ProviderGroup
			for _, g := range x.inv.ProviderGroups {
				if g.Gone == gone && (same(g.Name, name) || same(g.Name, text)) {
					found = append(found, g)
				}
			}
			if len(found) > 0 {
				return found[0], len(found) == 1
			}
		}
	}
	return ProviderGroup{}, false
}

// groupText is what follows group: in a file. Google's groups are called by their address, which has the domain already.
func (x *index) groupText(g ProviderGroup, domain string) string {
	if g.Gone || slices.ContainsFunc(append([]string{domain}, x.inv.Domains...), func(d string) bool { return strings.HasSuffix(strings.ToLower(g.Name), "@"+d) }) {
		return g.Name
	}
	return g.Name + "@" + domain
}

// groupKey is ref as it is stored, in the file and in the rows access is decided on.
func (x *index) groupKey(ref string) string {
	if !isProviderGroup(ref) {
		return ref
	}
	g, ok := x.providerGroup(ref)
	if !ok {
		return ref
	}
	return storedProvider + g.ID + " " + x.groupText(g, domainOf(ref))
}

// externalGroup is the stored ref with the group's name now. When another group has the name of one that is gone, the file
// shows the stored form, so that nobody saves the other one by accident.
func (x *index) externalGroup(ref string) string {
	id, _ := providerRef(ref)
	if id == "" {
		return ref
	}
	g, _ := x.providerGroup(ref)
	out := groupPrefix + x.groupText(g, domainOf(ref))
	if again, ok := x.providerGroup(out); !ok || again.ID != id {
		return ref
	}
	return out
}

// countsUnlisted reports whether a deny on ref is about Inventory.Unlisted too.
func (x *index) countsUnlisted(ref string) bool {
	if ref = strings.TrimPrefix(ref, addedBy); !isProviderGroup(ref) {
		return false
	}
	g, ok := x.providerGroup(ref)
	return ok && strings.HasPrefix(g.ID, SignInGroup)
}

// goneGroup reports whether ref names a group of the provider that is gone.
func (x *index) goneGroup(ref string) bool {
	ref = strings.TrimPrefix(ref, addedBy)
	if !isProviderGroup(ref) {
		return false
	}
	g, ok := x.providerGroup(ref)
	return ok && g.Gone
}

// providerMembers are the people of the provider's group ref, for a rule that denies or one that allows.
func providerMembers(c *collector, x *index, p, ref string, deny bool) []string {
	g, ok := x.providerGroup(ref)
	switch {
	case !x.inv.Team:
		c.add(p, "team_only", "groups are a team setting; in a personal workspace there is only you")
	case !ok && len(x.inv.ProviderGroups) == 0:
		c.add(p, "unknown_group", "%q is a group of a company's sign-in provider, and none is known here; an owner or admin turns on directory sync for the team in the console under Security", ref)
	case !ok:
		c.add(p, "unknown_group", "your company's sign-in provider has no group %q, or more than one that differ only in capitals", ref)
	case !g.Gone || deny:
		return g.Accounts
	}
	return nil
}

// eachGroupUse calls fn for every group a document names.
func eachGroupUse(d Document, fn func(path, ref string, deny bool)) {
	list := func(path string, refs []string, deny bool) {
		for i, ref := range refs {
			if ref = strings.TrimPrefix(ref, addedBy); strings.HasPrefix(ref, groupPrefix) {
				fn(pointer(path, i), ref, deny)
			}
		}
	}
	for i, r := range d.Rules {
		_, deny := r.Actions()
		list(pointer("/rules", i, "src"), r.Src, deny)
		list(pointer("/rules", i, "dst"), r.Dst, deny)
	}
	if d.ApproveNewMachines != nil {
		list("/approve_new_machines/except", d.ApproveNewMachines.Except, false)
	}
	for i, r := range d.ConfigSync {
		list(pointer("/config_sync", i, "dst"), r.Dst, false)
	}
}

// checkProviderGroups refuses a file somebody saves that names a group the provider has no more, or a domain that is not the
// team's. A stored file is not asked: its rules go on as ProviderGroup.Gone says.
func checkProviderGroups(c *collector, d Document, x *index) {
	if x.inv.KeepsGroups {
		return
	}
	eachGroupUse(d, func(path, ref string, _ bool) {
		if !isProviderGroup(ref) {
			return
		}
		g, ok := x.providerGroup(ref)
		id, text := providerRef(ref)
		switch {
		case !ok: // Compile says so
		case g.Gone && id != "":
			c.add(path, "unknown_group", "your company's sign-in provider has the group this rule named (%q) no more, and another one has its name now; write \"group:%s\" to use that one", text, text)
		case g.Gone:
			c.add(path, "unknown_group", "your company's sign-in provider has no group %q any more; take it out, or name another one", g.Name)
		case id != "":
			c.add(path, "unknown_group", "name a group of your company's sign-in provider as group:<name>@<domain>, not by its ID")
		case !slices.Contains(x.inv.Domains, domainOf(ref)):
			c.add(path, "unknown_group", "%s is not a verified domain of this team, so %q names nothing here", domainOf(ref), ref)
		}
	})
}

// providerRows are the stored groups of the provider that d names, with their people, and the IDs of those that are gone, of
// which only a deny needs the people.
func (x *index) providerRows(d Document) (out map[string][]string, gone []string) {
	out = map[string][]string{}
	eachGroupUse(d, func(_, ref string, deny bool) {
		if !isProviderGroup(ref) {
			return
		}
		g, ok := x.providerGroup(ref)
		if ok && (!g.Gone || deny) {
			out[x.groupKey(ref)] = g.Accounts
		}
		if ok && g.Gone && !slices.Contains(gone, g.ID) {
			gone = append(gone, g.ID)
		}
	})
	for _, r := range d.Rules {
		if _, deny := r.Actions(); deny && slices.ContainsFunc(slices.Concat(r.Src, r.Dst), x.countsUnlisted) {
			out[UnlistedGroup] = x.inv.Unlisted
		}
	}
	return out, gone
}

// DeniesProviderGroup reports whether a deny rule of a stored file is about the provider's group id.
func DeniesProviderGroup(src []byte, id string) (denies bool) {
	_, _, _ = RewriteFunc(src, func(s string, deny bool) (string, bool) {
		if named, _ := providerRef(strings.TrimPrefix(s, addedBy)); deny && named == id {
			denies = true
		}
		return s, true
	})
	return denies
}
