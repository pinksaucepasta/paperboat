package teams

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// maxPolicyEdits bounds one line's before and after; what is past it is counted.
const maxPolicyEdits = 30

// policyEdits is what a new version of the file changes, for its activity line: each rule added, removed or changed,
// and each group, tag or setting that differs. Both files are as people write them (names, not ids).
func policyEdits(before, after []byte) []audit.Change {
	oldRules, old := policyParts(before)
	newRules, now := policyParts(after)
	var edits []audit.Change
	removed := without(oldRules, newRules)
	added := without(newRules, oldRules)
	for _, rule := range added {
		// The same people and targets with other actions or ports is one changed rule.
		at := slices.IndexFunc(removed, func(r policyRule) bool { return r.about == rule.about })
		edit := audit.Change{Field: "rule", Before: "", After: rule.words}
		if at >= 0 {
			edit.Before = removed[at].words
			removed = slices.Delete(removed, at, at+1)
		}
		edits = append(edits, edit)
	}
	for _, rule := range removed {
		edits = append(edits, audit.Change{Field: "rule", Before: rule.words, After: ""})
	}
	fields := maps.Clone(old)
	maps.Copy(fields, now)
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		if old[field] != now[field] {
			edits = append(edits, audit.Change{Field: field, Before: clip(old[field]), After: clip(now[field])})
		}
	}
	if more := len(edits) - maxPolicyEdits; more > 0 {
		edits = append(edits[:maxPolicyEdits], audit.Change{Field: "more", Before: "", After: fmt.Sprintf("%d more changes", more)})
	}
	return edits
}

var (
	personInFile = regexp.MustCompile(`user:[^\s,"\]\[}{:]+@[^\s,"\]\[}{:]+`)
	peopleInList = regexp.MustCompile(`a member(?:, a member)+`)
)

// hidePeople keeps addresses out of the stored line: each person in the file reads as "a member" and is named as one the
// line is about, so that a reader looks the name up and it goes when the account does.
func hidePeople(edits []audit.Change, members []policy.Member) []audit.Target {
	accounts := map[string]string{}
	for _, m := range members {
		accounts["user:"+strings.ToLower(m.Email)] = m.AccountID
	}
	var targets []audit.Target
	hide := func(value any) string {
		s, _ := value.(string)
		s = personInFile.ReplaceAllStringFunc(s, func(person string) string {
			account := accounts[strings.ToLower(person)]
			if account != "" && !slices.ContainsFunc(targets, func(t audit.Target) bool { return t.ID == account }) {
				targets = append(targets, audit.Target{Type: "user", ID: account})
			}
			return "a member"
		})
		return peopleInList.ReplaceAllStringFunc(s, func(list string) string { return fmt.Sprintf("%d members", strings.Count(list, "a member")) })
	}
	for i := range edits {
		edits[i].Before, edits[i].After = hide(edits[i].Before), hide(edits[i].After)
	}
	return targets
}

type policyRule struct{ about, words string }

// policyParts is a file's rules in words and its other keys by name, each group and tag on its own.
func policyParts(source []byte) (rules []policyRule, fields map[string]string) {
	doc, _ := policy.Parse(source)
	for _, r := range doc.Rules {
		actions, deny := r.Actions()
		verb := "allow"
		if deny {
			verb = "deny"
		}
		who, what := strings.Join(r.Src, ", "), strings.Join(r.Dst, ", ")
		words := verb + " " + who + " on " + what + ": " + strings.Join(actions, ", ")
		if len(r.Ports) > 0 {
			ports := make([]string, len(r.Ports))
			for i, p := range r.Ports {
				ports[i] = p.String()
			}
			words += ", ports " + strings.Join(ports, ", ")
		}
		rules = append(rules, policyRule{about: who + "\n" + what, words: clip(words)})
	}
	fields = map[string]string{}
	raw, _ := json.Marshal(doc)
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(raw, &keys)
	delete(keys, "rules")
	delete(keys, "$schema")
	for key, value := range keys {
		var named map[string][]string
		if (key == "groups" || key == "tags") && json.Unmarshal(value, &named) == nil {
			for name, members := range named {
				fields[name] = strings.Join(members, ", ")
			}
			continue
		}
		fields[key] = strings.Trim(string(value), `"`)
	}
	return rules, fields
}

// without lists the rules of a that b does not have, as often as a has more of them.
func without(a, b []policyRule) []policyRule {
	have := map[string]int{}
	for _, r := range b {
		have[r.words]++
	}
	var out []policyRule
	for _, r := range a {
		if have[r.words] > 0 {
			have[r.words]--
			continue
		}
		out = append(out, r)
	}
	return out
}

// clip keeps one value of a line's before and after readable.
func clip(s string) string {
	const limit = 300
	if r := []rune(s); len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}
