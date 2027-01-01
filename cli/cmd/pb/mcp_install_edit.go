package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/tailscale/hujson"
	"go.yaml.in/yaml/v3"
)

// edit sets (entry) or removes (nil) the server name in an agent's file and returns the new file, what happened and the
// entry as written. Only the entry's own bytes change. The result is read again and must equal the old content with just
// that entry changed; anything else is refused.
func (a mcpAgent) edit(old []byte, name string, entry map[string]any) (next []byte, action, shown string, err error) {
	read, write, keys := a.file()
	before, err := read(old)
	if err != nil {
		return nil, "", "", err
	}
	want, err := mcpPlain(entry)
	if err != nil {
		return nil, "", "", err
	}
	servers, err := mcpObject(before, keys)
	if err != nil {
		return nil, "", "", err
	}
	existing, found := servers[name]
	switch {
	case found && !mcpIsPaperboat(existing):
		return nil, "", "", errMCPForeign
	case !found && entry == nil:
		return old, "absent", "", nil
	case found && entry != nil && reflect.DeepEqual(existing, any(want)):
		return old, "unchanged", "", nil
	}
	action = "added"
	if entry == nil {
		action = "removed"
	} else if found {
		action = "updated"
	}
	if next, shown, err = write(old, name, entry); err != nil {
		return nil, "", "", err
	}
	after, err := read(next)
	if err != nil {
		return nil, "", "", fmt.Errorf("the edited file would not be valid (%w)", err)
	}
	mcpSet(before, keys, name, want)
	if !reflect.DeepEqual(mcpWithoutEmpty(before, keys), mcpWithoutEmpty(after, keys)) {
		return nil, "", "", errors.New("its layout is one pb cannot edit without changing other settings; add the entry by hand")
	}
	return next, action, shown, nil
}

// file is how this agent's file is read and written, and where its servers are.
func (a mcpAgent) file() (read func([]byte) (map[string]any, error), write func([]byte, string, map[string]any) ([]byte, string, error), keys []string) {
	switch a.format {
	case mcpTOML:
		return mcpReadTOML, mcpWriteTOML, []string{"mcp_servers"}
	case mcpYAML:
		return mcpReadYAML, a.writeYAML, a.keys
	}
	return mcpReadJSON, a.writeJSON, a.keys
}

func (a mcpAgent) servers(data []byte) (map[string]any, error) {
	read, _, keys := a.file()
	root, err := read(data)
	if err != nil {
		return nil, err
	}
	return mcpObject(root, keys)
}

// mcpSameEntry reports whether an entry read from a file is what pb would write.
func mcpSameEntry(existing any, entry map[string]any) bool {
	want, err := mcpPlain(entry)
	return err == nil && want != nil && reflect.DeepEqual(existing, any(want))
}

// mcpPlain is entry as a JSON reader sees it.
func mcpPlain(entry map[string]any) (map[string]any, error) {
	if entry == nil {
		return nil, nil
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(raw, &out)
}

func mcpObject(root map[string]any, keys []string) (map[string]any, error) {
	at := root
	for _, key := range keys {
		value, ok := at[key]
		if !ok || value == nil {
			return nil, nil
		}
		next, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%q in it is not a list of servers", key)
		}
		at = next
	}
	return at, nil
}

func mcpSet(root map[string]any, keys []string, name string, want map[string]any) {
	at := root
	for _, key := range keys {
		next, _ := at[key].(map[string]any)
		if next == nil {
			next = map[string]any{}
			at[key] = next
		}
		at = next
	}
	if want == nil {
		delete(at, name)
		return
	}
	at[name] = want
}

// mcpWithoutEmpty makes "no servers" one thing, written or not.
func mcpWithoutEmpty(root map[string]any, keys []string) map[string]any {
	if servers, _ := mcpObject(root, keys); len(servers) == 0 && len(keys) == 1 {
		delete(root, keys[0])
	}
	return root
}

// mcpReadJSON reads JSON with comments and trailing commas (VS Code, Zed and OpenCode write them).
func mcpReadJSON(data []byte) (map[string]any, error) {
	root := map[string]any{}
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	if len(bytes.TrimSpace(data)) == 0 {
		return root, nil
	}
	plain, err := hujson.Standardize(append([]byte(nil), data...))
	if err != nil {
		return nil, fmt.Errorf("it is not valid JSON (%w)", err)
	}
	if err := json.Unmarshal(plain, &root); err != nil || root == nil {
		return nil, errors.New("it does not hold a JSON object")
	}
	return root, nil
}

func (a mcpAgent) writeJSON(data []byte, name string, entry map[string]any) ([]byte, string, error) {
	bom := []byte("\ufeff")
	body, hadBOM := bytes.CutPrefix(data, bom)
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}\n")
	}
	value, err := hujson.Parse(append([]byte(nil), body...))
	if err != nil {
		return nil, "", err
	}
	object, ok := value.Value.(*hujson.Object)
	if !ok {
		return nil, "", errors.New("it does not hold a JSON object")
	}
	depth := 1
	for _, key := range a.keys {
		member := mcpMember(object, key)
		if member == nil {
			mcpAppendMember(object, key, hujson.Value{Value: &hujson.Object{}}, depth)
			member = mcpMember(object, key)
		}
		if object, ok = member.Value.Value.(*hujson.Object); !ok {
			return nil, "", fmt.Errorf("%q in it is not a list of servers", key)
		}
		depth++
	}
	shown := ""
	if entry == nil {
		mcpRemoveMember(object, name)
	} else {
		var text bytes.Buffer
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent(strings.Repeat("  ", depth), "  ")
		if err := encoder.Encode(entry); err != nil {
			return nil, "", err
		}
		written, err := hujson.Parse(bytes.TrimSpace(text.Bytes()))
		if err != nil {
			return nil, "", err
		}
		shown = fmt.Sprintf("%q: %s", name, strings.ReplaceAll(strings.TrimSpace(text.String()), "\n"+strings.Repeat("  ", depth), "\n"))
		if member := mcpMember(object, name); member != nil {
			member.Value.Value = written.Value
		} else {
			mcpAppendMember(object, name, written, depth)
		}
	}
	out := value.Pack()
	if hadBOM {
		out = append(bom, out...)
	}
	return out, shown, nil
}

func mcpMemberName(member hujson.ObjectMember) string {
	literal, _ := member.Name.Value.(hujson.Literal)
	return literal.String()
}

func mcpMember(object *hujson.Object, name string) *hujson.ObjectMember {
	for i := range object.Members {
		if mcpMemberName(object.Members[i]) == name {
			return &object.Members[i]
		}
	}
	return nil
}

// mcpAppendMember adds a member on its own line after the last one; what stood before the closing brace (a comment,
// perhaps) stays where it was, after the member it belongs to.
func mcpAppendMember(object *hujson.Object, name string, value hujson.Value, depth int) {
	indent := "\n" + strings.Repeat("  ", depth)
	before := strings.TrimRight(string(object.AfterExtra), " \t\r\n") + indent
	value.BeforeExtra, value.AfterExtra = hujson.Extra(" "), nil
	object.Members = append(object.Members, hujson.ObjectMember{Name: hujson.Value{BeforeExtra: hujson.Extra(before), Value: hujson.String(name)}, Value: value})
	object.AfterExtra = hujson.Extra("\n" + strings.Repeat("  ", depth-1))
}

// mcpRemoveMember takes a member out. A comment before it stays (it may belong to the line above), and a file without a
// trailing comma does not get one: most agents read strict JSON.
func mcpRemoveMember(object *hujson.Object, name string) {
	i := slices.IndexFunc(object.Members, func(m hujson.ObjectMember) bool { return mcpMemberName(m) == name })
	if i < 0 {
		return
	}
	removed := object.Members[i]
	object.Members = slices.Delete(object.Members, i, i+1)
	kept := strings.TrimRight(string(removed.Name.BeforeExtra), " \t\r\n")
	if i < len(object.Members) {
		next := &object.Members[i].Name
		next.BeforeExtra = hujson.Extra(kept + string(next.BeforeExtra))
		return
	}
	if i > 0 && removed.Value.AfterExtra == nil {
		last := &object.Members[i-1].Value
		kept = string(last.AfterExtra) + kept
		last.AfterExtra = nil
	}
	object.AfterExtra = hujson.Extra(kept + string(object.AfterExtra))
}

func mcpReadTOML(data []byte) (map[string]any, error) {
	root := map[string]any{}
	if err := toml.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &root); err != nil {
		return nil, fmt.Errorf("it is not valid TOML (%w)", err)
	}
	// Numbers and dates keep their types on both sides of the comparison.
	return root, nil
}

// mcpWriteTOML replaces the lines of the [mcp_servers.<name>] table, and of its sub-tables, in Codex's config.toml.
func mcpWriteTOML(data []byte, name string, entry map[string]any) ([]byte, string, error) {
	var kept strings.Builder
	skipping := false
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if parts, ok := mcpTOMLTable(line); ok {
			skipping = len(parts) >= 2 && parts[0] == "mcp_servers" && parts[1] == name
		}
		if !skipping {
			kept.WriteString(line)
		}
	}
	text := strings.TrimRight(kept.String(), "\r\n")
	block := ""
	if entry != nil {
		block = mcpTOMLBlock(name, entry)
		if text != "" {
			text += "\n\n"
		}
	} else if text != "" {
		text += "\n"
	}
	return []byte(text + block), block, nil
}

func mcpTOMLBlock(name string, entry map[string]any) string {
	block := "[mcp_servers." + name + "]\n"
	for _, key := range []string{"command", "args", "url"} {
		switch value := entry[key].(type) {
		case string:
			block += key + " = " + mcpTOMLString(value) + "\n"
		case []string:
			words := make([]string, len(value))
			for i := range value {
				words[i] = mcpTOMLString(value[i])
			}
			block += key + " = [" + strings.Join(words, ", ") + "]\n"
		}
	}
	return block
}

// mcpTOMLTable is the dotted key of a table header line, in unquoted parts. A line inside a multi-line string that looks
// like a header would be taken for one; edit's comparison then refuses the file.
func mcpTOMLTable(line string) ([]string, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "[") {
		return nil, false
	}
	var parts []string
	var part strings.Builder
	var quote rune
	for _, r := range strings.TrimLeft(line, "[") {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			part.WriteRune(r)
		case r == '"' || r == '\'':
			quote = r
		case r == '.' || r == ']':
			parts = append(parts, strings.TrimSpace(part.String()))
			part.Reset()
			if r == ']' {
				return parts, true
			}
		default:
			part.WriteRune(r)
		}
	}
	return nil, false
}

func mcpTOMLString(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range value {
		switch {
		case r == '"' || r == '\\':
			out.WriteByte('\\')
			out.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&out, `\u%04X`, r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String() + `"`
}

func mcpReadYAML(data []byte) (map[string]any, error) {
	root := map[string]any{}
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("it is not valid YAML (%w)", err)
	}
	plain, err := mcpPlain(root) // numbers as the wanted entry has them
	if err != nil {
		return nil, fmt.Errorf("it has a key that is not text (%w)", err)
	}
	if plain == nil {
		plain = map[string]any{}
	}
	return plain, nil
}

// writeYAML replaces the block <name>: under the agent's top-level key (Goose's extensions:). A layout it does not
// expect, such as a quoted name or an inline map, fails edit's comparison and is refused.
func (a mcpAgent) writeYAML(data []byte, name string, entry map[string]any) ([]byte, string, error) {
	section := a.keys[0] + ":"
	lines := strings.SplitAfter(string(data), "\n")
	start := slices.IndexFunc(lines, func(line string) bool {
		rest, ok := strings.CutPrefix(line, section)
		rest, _, _ = strings.Cut(rest, " #")
		return ok && slices.Contains([]string{"", "{}", "null", "~"}, strings.TrimSpace(rest))
	})
	if start < 0 {
		if text := strings.TrimRight(string(data), "\r\n"); text != "" {
			lines = []string{text + "\n"}
		} else {
			lines = nil
		}
		start = len(lines)
		lines = append(lines, section+"\n")
	}
	if rest := strings.TrimSpace(strings.TrimPrefix(lines[start], section)); rest != "" && !strings.HasPrefix(rest, "#") {
		lines[start] = section + "\n"
	}
	if !strings.HasSuffix(lines[start], "\n") {
		lines[start] += "\n"
	}
	indent, skipping, inside := "", false, true
	var kept []string
	for _, line := range lines[start+1:] {
		text := strings.TrimSpace(line)
		if inside && text != "" {
			margin := line[:len(line)-len(strings.TrimLeft(line, " "))]
			comment := strings.HasPrefix(text, "#")
			if indent == "" && !comment {
				indent = margin
			}
			if margin == "" && !comment {
				skipping, inside = false, false
			} else if len(margin) <= len(indent) {
				skipping = !comment && margin == indent && strings.HasPrefix(text, name+":")
			}
		}
		if !skipping {
			kept = append(kept, line)
		}
	}
	if indent == "" {
		indent = "  "
	}
	block := ""
	if entry != nil {
		block = indent + name + ":\n"
		for _, key := range slices.Sorted(maps.Keys(entry)) {
			value, err := json.Marshal(entry[key]) // JSON is YAML
			if err != nil {
				return nil, "", err
			}
			block += indent + indent + key + ": " + string(value) + "\n"
		}
	}
	return []byte(strings.Join(lines[:start+1], "") + block + strings.Join(kept, "")), block, nil
}
