package policy

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/jsonfile"
	"github.com/tailscale/hujson"
)

// Parse reads a policy file: JSON with comments and trailing commas (HuJSON). Unknown keys,
// duplicate keys and wrong types are errors with the path where they occur. Every message
// starts with the line and column. Parse checks only the shape; Compile checks names against a workspace.
func Parse(src []byte) (Document, Errors) {
	var c collector
	v, err := hujson.Parse(src)
	if err != nil {
		c.add("", "syntax", "%s", syntaxMessage(err))
		return Document{}, c.errs
	}
	var d Document
	obj, ok := object(&c, "", v)
	if !ok {
		return Document{}, located(src, v, c.errs.sorted())
	}
	for _, m := range members(&c, "", obj) {
		p := pointer("", m.name)
		switch m.name {
		case "$schema":
			d.Schema, _ = str(&c, p, m.value)
		case "allow_private_access":
			if b, ok := boolean(&c, p, m.value); ok {
				d.AllowPrivateAccess = &b
			}
		case "hold_files":
			who, ok := str(&c, p, m.value)
			if ok && !slices.Contains(holdFiles, who) {
				c.add(p, "unknown_access", "%q cannot hold files; use off, own, team or any", who)
			} else {
				d.HoldFiles = who
			}
		case "approve_new_machines":
			d.ApproveNewMachines = parseApproveNewMachines(&c, p, m.value)
		case "default_access":
			d.DefaultAccess = parseDefaultAccess(&c, p, m.value)
		case "recording_sharing":
			mode, ok := str(&c, p, m.value)
			if ok && mode != RecordingSharingAnyone && mode != RecordingSharingEmails && mode != RecordingSharingOff {
				c.add(p, "unknown_access", "%q is not a recording sharing; use anyone, emails or off", mode)
			} else {
				d.RecordingSharing = mode
			}
		case "terminal_sharing":
			mode, ok := str(&c, p, m.value)
			if ok && mode != RecordingSharingAnyone && mode != RecordingSharingEmails && mode != RecordingSharingOff {
				c.add(p, "unknown_access", "%q is not a terminal sharing; use anyone, emails or off", mode)
			} else {
				d.TerminalSharing = mode
			}
		case "recording_start":
			who, ok := str(&c, p, m.value)
			if ok && who != RecordingStartAnyone && who != RecordingStartAdmins {
				c.add(p, "unknown_access", "%q cannot start recordings; use anyone or admins", who)
			} else {
				d.RecordingStart = who
			}
		case "groups":
			d.Groups = stringListMap(&c, p, m.value)
		case "tags":
			d.Tags = stringListMap(&c, p, m.value)
		case "rules":
			d.Rules = parseRules(&c, p, m.value)
		case "tests":
			d.Tests = parseTests(&c, p, m.value)
		case "config_sync":
			d.ConfigSync = parseConfigSync(&c, p, m.value)
		default:
			c.unknownField(p, m.name, "$schema", "allow_private_access", "hold_files", "approve_new_machines", "default_access", "recording_sharing", "recording_start", "terminal_sharing", "groups", "tags", "rules", "tests", "config_sync")
		}
	}
	return d, located(src, v, c.errs.sorted())
}

// located writes the line and column of each error's path before its message.
func located(src []byte, v hujson.Value, errs Errors) Errors {
	if len(errs) == 0 {
		return errs
	}
	loc := jsonfile.Locate(src, v)
	for i, e := range errs {
		path := strings.Split(e.Path, "/")[1:]
		if e.Path == "" {
			path = nil
		}
		for j, part := range path {
			path[j] = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		}
		line, col, valueCol := loc.Key(path)
		if e.Code != "unknown_field" && valueCol > 0 {
			col = valueCol
		}
		if e.Code == "duplicate_key" {
			for _, d := range loc.Duplicates {
				if slices.Equal(d.Path, path) {
					line, col = loc.LineCol(d.Offset)
				}
			}
		}
		errs[i].Message = fmt.Sprintf("line %d, column %d: %s", line, col, e.Message)
	}
	return errs
}

func (c *collector) unknownField(path, name string, allowed ...string) {
	hint := ""
	if s := jsonfile.Suggest(name, allowed); s != "" {
		hint = fmt.Sprintf(". Did you mean %q?", s)
	}
	c.add(path, "unknown_field", "unknown field %q; allowed: %s%s", name, strings.Join(allowed, ", "), hint)
}

func syntaxMessage(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, "hujson: ")
	return "the file is not valid JSON or HuJSON: " + s
}

type member struct {
	name  string
	value hujson.Value
}

func object(c *collector, path string, v hujson.Value) (*hujson.Object, bool) {
	o, ok := v.Value.(*hujson.Object)
	if !ok {
		c.add(path, "wrong_type", "must be an object")
	}
	return o, ok
}

func members(c *collector, path string, o *hujson.Object) []member {
	seen := map[string]bool{}
	out := make([]member, 0, len(o.Members))
	for _, m := range o.Members {
		name := m.Name.Value.(hujson.Literal).String()
		if seen[name] {
			c.add(pointer(path, name), "duplicate_key", "key %q appears more than once", name)
			continue
		}
		seen[name] = true
		out = append(out, member{name: name, value: m.Value})
	}
	return out
}

func array(c *collector, path string, v hujson.Value) ([]hujson.Value, bool) {
	a, ok := v.Value.(*hujson.Array)
	if !ok {
		c.add(path, "wrong_type", "must be a list")
		return nil, false
	}
	return a.Elements, true
}

func str(c *collector, path string, v hujson.Value) (string, bool) {
	l, ok := v.Value.(hujson.Literal)
	if !ok || l.Kind() != '"' {
		c.add(path, "wrong_type", "must be a string")
		return "", false
	}
	return l.String(), true
}

func boolean(c *collector, path string, v hujson.Value) (bool, bool) {
	l, ok := v.Value.(hujson.Literal)
	if !ok || (l.Kind() != 't' && l.Kind() != 'f') {
		c.add(path, "wrong_type", "must be true or false")
		return false, false
	}
	return l.Bool(), true
}

func stringList(c *collector, path string, v hujson.Value) []string {
	items, ok := array(c, path, v)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		if s, ok := str(c, pointer(path, i), item); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringListMap(c *collector, path string, v hujson.Value) map[string][]string {
	o, ok := object(c, path, v)
	if !ok {
		return nil
	}
	out := map[string][]string{}
	for _, m := range members(c, path, o) {
		out[m.name] = stringList(c, pointer(path, m.name), m.value)
	}
	return out
}

func parseApproveNewMachines(c *collector, path string, v hujson.Value) *ApproveNewMachines {
	if l, ok := v.Value.(hujson.Literal); ok && (l.Kind() == 't' || l.Kind() == 'f') {
		return &ApproveNewMachines{Off: !l.Bool()}
	}
	o, ok := v.Value.(*hujson.Object)
	if !ok {
		c.add(path, "wrong_type", "must be true, false or {\"except\": [...]}")
		return nil
	}
	var out ApproveNewMachines
	have := false
	for _, m := range members(c, path, o) {
		if m.name != "except" {
			c.unknownField(pointer(path, m.name), m.name, "except")
			continue
		}
		have = true
		out.Except = stringList(c, pointer(path, "except"), m.value)
	}
	if !have {
		c.add(pointer(path, "except"), "required", "approve_new_machines needs \"except\", or is true or false")
	}
	return &out
}

func parseDefaultAccess(c *collector, path string, v hujson.Value) *DefaultAccess {
	o, ok := object(c, path, v)
	if !ok {
		return nil
	}
	var out DefaultAccess
	for _, m := range members(c, path, o) {
		fp := pointer(path, m.name)
		if m.name != "tunnels" {
			c.unknownField(fp, m.name, "tunnels")
			continue
		}
		mode, ok := str(c, fp, m.value)
		if !ok {
			continue
		}
		if mode != AccessPublic && mode != AccessPrivate && mode != AccessTeam {
			c.add(fp, "unknown_access", "%q is not an access; use public, private or team", mode)
			continue
		}
		out.Tunnels = mode
	}
	return &out
}

func parseRules(c *collector, path string, v hujson.Value) []Rule {
	items, ok := array(c, path, v)
	if !ok {
		return nil
	}
	out := make([]Rule, len(items))
	for i, item := range items {
		p := pointer(path, i)
		o, ok := object(c, p, item)
		if !ok {
			continue
		}
		var r Rule
		have := map[string]bool{}
		for _, m := range members(c, p, o) {
			fp := pointer(p, m.name)
			have[m.name] = true
			switch m.name {
			case "src":
				r.Src = stringList(c, fp, m.value)
			case "dst":
				r.Dst = stringList(c, fp, m.value)
			case "allow":
				r.Allow = stringList(c, fp, m.value)
			case "deny":
				r.Deny = stringList(c, fp, m.value)
			case "ports":
				r.Ports = parsePorts(c, fp, m.value)
			case "note":
				r.Note, _ = str(c, fp, m.value)
			default:
				c.unknownField(fp, m.name, "src", "dst", "allow", "deny", "ports", "note")
			}
		}
		for _, k := range []string{"src", "dst"} {
			if !have[k] {
				c.add(pointer(p, k), "required", "a rule needs %q", k)
			}
		}
		if have["allow"] == have["deny"] {
			c.add(p, "allow_or_deny", "a rule has exactly one of \"allow\" and \"deny\"")
		}
		out[i] = r
	}
	return out
}

func parseTests(c *collector, path string, v hujson.Value) []Test {
	items, ok := array(c, path, v)
	if !ok {
		return nil
	}
	out := make([]Test, len(items))
	for i, item := range items {
		p := pointer(path, i)
		o, ok := object(c, p, item)
		if !ok {
			continue
		}
		var t Test
		have := map[string]bool{}
		for _, m := range members(c, p, o) {
			fp := pointer(p, m.name)
			have[m.name] = true
			switch m.name {
			case "src":
				t.Src, _ = str(c, fp, m.value)
			case "dst":
				t.Dst, _ = str(c, fp, m.value)
			case "allow":
				t.Allow = stringList(c, fp, m.value)
			case "deny":
				t.Deny = stringList(c, fp, m.value)
			default:
				c.unknownField(fp, m.name, "src", "dst", "allow", "deny")
			}
		}
		for _, k := range []string{"src", "dst"} {
			if !have[k] {
				c.add(pointer(p, k), "required", "a test needs %q", k)
			}
		}
		if !have["allow"] && !have["deny"] {
			c.add(p, "required", "a test needs \"allow\" or \"deny\"")
		}
		out[i] = t
	}
	return out
}

func parsePorts(c *collector, path string, v hujson.Value) []PortRange {
	items, ok := array(c, path, v)
	if !ok {
		return nil
	}
	out := make([]PortRange, 0, len(items))
	for i, item := range items {
		p := pointer(path, i)
		l, ok := item.Value.(hujson.Literal)
		var r PortRange
		switch {
		case ok && l.Kind() == '0':
			n, err := strconv.Atoi(string(l))
			if err != nil {
				ok = false
				break
			}
			r = PortRange{From: n, To: n}
		case ok && l.Kind() == '"':
			r, ok = parsePortRange(l.String())
		default:
			ok = false
		}
		if !ok || r.From < 1 || r.To > 65535 || r.From > r.To {
			c.add(p, "invalid_port", "a port is a number from 1 to 65535 or a range like \"8000-8100\"")
			continue
		}
		out = append(out, r)
	}
	return out
}

func parsePortRange(s string) (PortRange, bool) {
	a, b, found := strings.Cut(s, "-")
	from, err := strconv.Atoi(a)
	if err != nil {
		return PortRange{}, false
	}
	if !found {
		return PortRange{From: from, To: from}, true
	}
	to, err := strconv.Atoi(b)
	return PortRange{From: from, To: to}, err == nil
}

func parseConfigSync(c *collector, path string, v hujson.Value) []ConfigSyncRule {
	items, ok := array(c, path, v)
	if !ok {
		return nil
	}
	out := make([]ConfigSyncRule, len(items))
	for i, item := range items {
		p := pointer(path, i)
		o, ok := object(c, p, item)
		if !ok {
			continue
		}
		var r ConfigSyncRule
		have := map[string]bool{}
		for _, m := range members(c, p, o) {
			fp := pointer(p, m.name)
			have[m.name] = true
			switch m.name {
			case "dst":
				r.Dst = stringList(c, fp, m.value)
			case "repository":
				r.Repository, _ = str(c, fp, m.value)
			case "branch":
				r.Branch, _ = str(c, fp, m.value)
			case "allow_other_repository":
				if allow, ok := boolean(c, fp, m.value); ok {
					r.AllowOtherRepository = &allow
				}
			case "start":
				if r.Start, ok = str(c, fp, m.value); ok && r.Start != ConfigSyncStartAutomatic {
					c.add(fp, "invalid_start", "start is \"automatic\", not %q; leave it out and each machine's owner starts config sync", r.Start)
				}
			case "sync":
				c.add(fp, "unknown_field", "unknown field \"sync\". Write \"start\": \"automatic\".")
			case "note":
				r.Note, _ = str(c, fp, m.value)
			default:
				c.unknownField(fp, m.name, "dst", "repository", "branch", "allow_other_repository", "start", "note")
			}
		}
		for _, k := range []string{"dst", "repository"} {
			if !have[k] {
				c.add(pointer(p, k), "required", "a config_sync rule needs %q", k)
			}
		}
		out[i] = r
	}
	return out
}
