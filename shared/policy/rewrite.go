package policy

import (
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

// RewriteFunc rewrites the references of a policy file: every string in src, dst, tags,
// groups and tests is passed to fn, which returns its replacement and whether to keep it; deny says that a deny rule holds
// it. A
// dropped list entry is deleted; a rule left with no src or dst, and a test whose src or dst
// was dropped, is deleted too, so a name that comes back later never inherits access.
// Comments and layout are kept. changed is false when fn changed nothing.
func RewriteFunc(src []byte, fn func(ref string, deny bool) (string, bool)) (out []byte, changed bool, err error) {
	v, err := hujson.Parse(src)
	if err != nil {
		return nil, false, err
	}
	r := rewriter{fn: fn}
	r.value(&v, true)
	if root, ok := v.Value.(*hujson.Object); ok {
		for i := range root.Members {
			m := &root.Members[i]
			switch literal(m.Name) {
			case "rules":
				r.dropIncomplete(&m.Value)
			case "tests", "config_sync":
				r.dropIncomplete(&m.Value)
			}
		}
	}
	if !r.changed {
		return src, false, nil
	}
	return v.Pack(), true, nil
}

type rewriter struct {
	fn      func(string, bool) (string, bool)
	rules   bool // inside "rules"
	deny    bool // inside a deny rule
	dropped map[*hujson.Object]bool
	changed bool
}

func literal(v hujson.Value) string {
	if l, ok := v.Value.(hujson.Literal); ok && l.Kind() == '"' {
		return l.String()
	}
	return ""
}

func (r *rewriter) apply(v *hujson.Value) bool {
	l, ok := v.Value.(hujson.Literal)
	if !ok || l.Kind() != '"' {
		return true
	}
	to, keep := r.fn(l.String(), r.deny)
	if !keep {
		r.changed = true
		return false
	}
	if to != l.String() {
		v.Value = hujson.String(to)
		r.changed = true
	}
	return true
}

// value walks v; refs is false under keys whose strings are not references (note, $schema,
// allow, deny, ports).
func (r *rewriter) value(v *hujson.Value, refs bool) bool {
	switch x := v.Value.(type) {
	case hujson.Literal:
		if refs {
			return r.apply(v)
		}
	case *hujson.Object:
		outer := *r
		defer func() { r.rules, r.deny = outer.rules, outer.deny }()
		r.deny = r.rules && slices.ContainsFunc(x.Members, func(m hujson.ObjectMember) bool { return literal(m.Name) == "deny" })
		for i := range x.Members {
			name := literal(x.Members[i].Name)
			r.rules = outer.rules || name == "rules"
			inner := refs && name != "note" && name != "$schema" && name != "allow" && name != "deny" && name != "ports" && name != "repository" && name != "branch"
			if !r.value(&x.Members[i].Value, inner) {
				if r.dropped == nil {
					r.dropped = map[*hujson.Object]bool{}
				}
				r.dropped[x] = true
			}
		}
	case *hujson.Array:
		var lead hujson.Extra
		if len(x.Elements) > 0 {
			lead = x.Elements[0].BeforeExtra
		}
		kept := x.Elements[:0]
		for i := range x.Elements {
			e := x.Elements[i]
			if r.value(&e, refs) {
				kept = append(kept, e)
			}
		}
		x.Elements = kept
		if len(kept) > 0 {
			kept[0].BeforeExtra = lead
		}
	}
	return true
}

// dropIncomplete deletes rules or tests that lost a src or dst: an emptied list, or a test's
// single src/dst string that was dropped.
func (r *rewriter) dropIncomplete(list *hujson.Value) {
	a, ok := list.Value.(*hujson.Array)
	if !ok {
		return
	}
	kept := a.Elements[:0]
	for _, e := range a.Elements {
		if r.incomplete(e) {
			r.changed = true
			continue
		}
		kept = append(kept, e)
	}
	a.Elements = kept
}

func (r *rewriter) incomplete(e hujson.Value) bool {
	o, ok := e.Value.(*hujson.Object)
	if !ok {
		return false
	}
	if r.dropped[o] {
		return true
	}
	for _, m := range o.Members {
		if name := literal(m.Name); name == "src" || name == "dst" {
			if l, ok := m.Value.Value.(*hujson.Array); ok && len(l.Elements) == 0 {
				return true
			}
		}
	}
	return false
}

// Internalize turns names into stable IDs for storage: machine:<name> → machine:#<id>,
// user:<email> → user:#<account>, tunnel:<name> → tunnel:#<id>, service:<machine>/<name> →
// service:#<id> (an IP or range after it stays) and service:<machine>/* → service:#<machine id>/*, a config_sync repository → #<id> <name>
// and a group of the provider → group:#<id> <name>@<domain>. Names that do not resolve are left as they are
// (Validate reports them). Stored files survive renames and alias collisions unchanged.
func Internalize(src []byte, inv Inventory) ([]byte, error) {
	x := newIndex(inv)
	out, _, err := RewriteFunc(src, func(s string, _ bool) (string, bool) {
		if strings.HasPrefix(s, addedBy) {
			return addedByKey(x, s), true
		}
		if isProviderGroup(s) {
			return x.groupKey(s), true
		}
		if name, ok := strings.CutPrefix(s, "machine:"); ok && name != "*" && !strings.HasPrefix(name, "#") {
			if m, code := x.tagged(name); code == "" {
				return "machine:#" + m.ID, true
			}
		}
		if strings.HasPrefix(s, "user:") && !strings.HasPrefix(s, "user:#") {
			if a, ok := x.user(s); ok {
				return "user:#" + a, true
			}
		}
		if r, ok := x.resources[s]; ok {
			return "tunnel:#" + r.ID, true
		}
		if name, ok := strings.CutPrefix(s, "service:"); ok && name != "*" && !strings.HasPrefix(name, "#") {
			if machine, all := strings.CutSuffix(name, "/*"); all {
				if m, code := x.machine(machine); code == "" {
					return "service:#" + m.ID + "/*", true
				}
			} else if t, ok := x.target(s); ok {
				if t.Range != "" {
					return "service:#" + t.ID + "/" + t.Range, true
				}
				return "service:#" + t.ID, true
			}
		}
		return s, true
	})
	if err != nil {
		return nil, err
	}
	return rewriteRepositories(out, x.internalRepository)
}

// Externalize renders a stored file with current names, dropping references to machines,
// members, tunnels and services no longer in the workspace; a deny keeps a service that is gone (Service.Gone), and an
// added-by: target who left while a machine they added is still there (Inventory.Left).
func Externalize(src []byte, inv Inventory) ([]byte, error) {
	x := newIndex(inv)
	src, err := nameLeftAdders(src, x)
	if err != nil {
		return nil, err
	}
	out, _, err := RewriteFunc(src, func(s string, deny bool) (string, bool) {
		if who, ok := strings.CutPrefix(s, addedBy+"user:#"); ok {
			m, ok := x.byAccount[who]
			if !ok {
				m, ok = x.left["user:#"+who]
			}
			return addedBy + "user:" + strings.ToLower(m.Email), ok
		}
		if ref := strings.TrimPrefix(s, addedBy); isProviderGroup(ref) {
			return strings.TrimSuffix(s, ref) + x.externalGroup(ref), true
		}
		if id, ok := strings.CutPrefix(s, "machine:#"); ok {
			if a, ok := x.apps[id]; ok {
				return "machine:" + x.appName(a), true
			}
			m, ok := x.byMachineID[id]
			return "machine:" + x.machineName(m), ok
		}
		if id, ok := strings.CutPrefix(s, "user:#"); ok {
			m, ok := x.byAccount[id]
			return "user:" + strings.ToLower(m.Email), ok
		}
		if id, ok := strings.CutPrefix(s, "tunnel:#"); ok {
			_, ok := x.resourceIDs[id]
			return x.targetLabel(Target{Kind: "tunnel", ID: id}), ok
		}
		if id, ok := strings.CutPrefix(s, "service:#"); ok {
			if machine, all := strings.CutSuffix(id, "/*"); all {
				m, ok := x.byMachineID[machine]
				return "service:" + x.machineName(m) + "/*", ok
			}
			id, within, _ := strings.Cut(id, "/")
			svc, ok := x.serviceIDs[id]
			return x.targetLabel(Target{Kind: "service", ID: id, Range: within}), ok && (deny || !svc.Gone)
		}
		return s, true
	})
	if err != nil {
		return nil, err
	}
	return rewriteRepositories(out, x.externalRepository)
}

// nameLeftAdders names who left the team beside each added-by:group: target of a group they are still in, because
// Externalize takes them out of the group: the machines they added stay covered, and joining again gives them nothing.
func nameLeftAdders(src []byte, x *index) ([]byte, error) {
	if len(x.left) == 0 {
		return src, nil
	}
	v, err := hujson.Parse(src)
	if err != nil {
		return nil, err
	}
	left, changed := map[string][]string{}, false
	eachMember(v, "groups", func(groups hujson.Value) {
		root, _ := groups.Value.(*hujson.Object)
		if root == nil {
			return
		}
		for _, g := range root.Members {
			people, _ := g.Value.Value.(*hujson.Array)
			if people == nil {
				continue
			}
			for _, e := range people.Elements {
				if _, ok := x.left[literal(e)]; ok {
					left[addedBy+literal(g.Name)] = append(left[addedBy+literal(g.Name)], addedBy+literal(e))
				}
			}
		}
	})
	for _, list := range []string{"rules", "config_sync"} {
		eachMember(v, list, func(rules hujson.Value) {
			all, _ := rules.Value.(*hujson.Array)
			if all == nil {
				return
			}
			for _, r := range all.Elements {
				denies := false
				eachMember(r, "deny", func(hujson.Value) { denies = true })
				eachMember(r, "dst", func(dst hujson.Value) {
					a, _ := dst.Value.(*hujson.Array)
					if a == nil {
						return
					}
					for _, e := range a.Elements {
						for _, who := range append(x.leftProviderGroup(literal(e), denies), left[literal(e)]...) {
							if !slices.ContainsFunc(a.Elements, func(e hujson.Value) bool { return literal(e) == who }) {
								a.Elements, changed = append(a.Elements, hujson.Value{BeforeExtra: hujson.Extra(" "), Value: hujson.String(who)}), true
							}
						}
					}
				})
			}
		})
	}
	if !changed {
		return src, nil
	}
	return v.Pack(), nil
}

// leftProviderGroup are the added-by: targets of who left the team while they were in the provider's group target names, and in
// a deny on a group at sign-in also of whose groups were left out.
func (x *index) leftProviderGroup(target string, denies bool) (out []string) {
	add := func(accounts []string) {
		for _, account := range accounts {
			if _, ok := x.left["user:#"+account]; ok {
				out = append(out, addedBy+"user:#"+account)
			}
		}
	}
	if denies && strings.HasPrefix(target, addedBy) && x.countsUnlisted(target) {
		add(x.inv.UnlistedLeft)
	}
	id, _ := providerRef(strings.TrimPrefix(target, addedBy))
	for _, g := range x.inv.ProviderGroups {
		if id != "" && g.ID == id {
			add(g.Left)
		}
	}
	return out
}

// eachMember calls fn with every value v, an object, has under name.
func eachMember(v hujson.Value, name string, fn func(hujson.Value)) {
	if o, ok := v.Value.(*hujson.Object); ok {
		for _, m := range o.Members {
			if literal(m.Name) == name {
				fn(m.Value)
			}
		}
	}
}

// NamedAccounts lists the accounts a stored file names; ok is false when the file does not parse or names a member by
// email, which only the whole member list resolves.
func NamedAccounts(src []byte) (accounts []string, ok bool) {
	ok = true
	_, _, err := RewriteFunc(src, func(s string, _ bool) (string, bool) {
		s = strings.TrimPrefix(s, addedBy)
		if account, id := strings.CutPrefix(s, "user:#"); id {
			accounts = append(accounts, account)
		} else if strings.HasPrefix(s, "user:") {
			ok = false
		}
		return s, true
	})
	return accounts, ok && err == nil
}

// LosesDeny reports whether a deny of a stored file names a service inv no longer knows, which Externalize would drop.
func LosesDeny(src []byte, inv Inventory) bool {
	x, lost := newIndex(inv), false
	_, _, _ = RewriteFunc(src, func(s string, deny bool) (string, bool) {
		if id, ok := strings.CutPrefix(s, "service:#"); ok && deny && !strings.HasSuffix(id, "/*") {
			id, _, _ = strings.Cut(id, "/")
			_, known := x.serviceIDs[id]
			lost = lost || !known
		}
		return s, true
	})
	return lost
}
