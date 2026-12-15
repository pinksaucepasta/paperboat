// Package mcpcatalog is the one list of Paperboat MCP tools. `pb mcp` (local, stdio) serves every tool in it;
// the server's hosted MCP endpoint serves the tools that are not LocalOnly. Both take each tool's name, input
// schema and annotations from here, so an agent sees the same tool shape wherever it connects.
//
// catalog.json is generated from the pb command tree (cli/cmd/pb, TestMCPCatalogCurrent); never edit it by hand.
//
// Prior art: NetBird serves one catalog for its REST replay tools (netbird management/internals/modules/mcpapi/catalog.go)
// and fails CI when the catalog drifts from the API; Coder keeps one tool list for its local and remote MCP (codersdk/toolsdk).
package mcpcatalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed catalog.json
var catalogJSON []byte

// Tool is one MCP tool: a pb command run with --json.
type Tool struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Command is the pb command path, e.g. ["machine", "list"].
	Command []string `json:"command"`
	// Args are the input properties passed as positional arguments, in order. An array property expands to one
	// argument per item. Every other input property is a flag: its name with "_" for "-" (value_file is --value-file).
	Args []string `json:"args,omitempty"`
	// DashArgs is an array input property passed after "--" (pb exec's command).
	DashArgs string `json:"dash_args,omitempty"`
	// InputSchema is a JSON Schema object (draft 2020-12) for the tool's arguments.
	InputSchema json.RawMessage `json:"input_schema"`
	ReadOnly    bool            `json:"read_only"`
	Destructive bool            `json:"destructive"`
	Idempotent  bool            `json:"idempotent"`
	// OpenWorld is true when the tool reaches beyond Paperboat's own records: runs a program on a machine, sends
	// local files off the machine, exposes something publicly or contacts a person.
	OpenWorld bool `json:"open_world"`
	// Toolset is the area the tool belongs to (machines, tunnels, ...): agents and people choose tools by toolset.
	Toolset string `json:"toolset"`
	// LocalOnly tools need this machine's pb runtime or the peer network; the hosted endpoint does not serve them.
	LocalOnly bool `json:"local_only"`
	// TimeoutSeconds bounds one call.
	TimeoutSeconds int `json:"timeout_seconds"`
}

var (
	loadOnce sync.Once
	tools    []Tool
	loadErr  error
)

// Tier is how much a tool may do. A tool's tier follows from its annotations alone (Tailscale's tailscale-mcp derives
// annotations and gates from one tier, ~/ref/tailscale-mcp/crates/tailscale-mcp/src/meta.rs), so a tool cannot be
// annotated as one thing and gated as another.
type Tier int

const (
	// TierRead changes nothing and sends nothing off the machine.
	TierRead Tier = iota
	// TierWrite changes Paperboat records without deleting, overwriting or exposing anything.
	TierWrite
	// TierRisky deletes or overwrites, runs a program, sends local files off the machine, exposes something publicly
	// or contacts a person: every call needs the person's own approval, which the agent cannot give.
	TierRisky
)

// Tier returns the tool's tier.
func (t Tool) Tier() Tier {
	switch {
	case t.Destructive || t.OpenWorld:
		return TierRisky
	case t.ReadOnly:
		return TierRead
	}
	return TierWrite
}

// Tools returns the catalog in its file order. The embedded file is checked by tests in this package, so an
// error here means a broken build.
func Tools() ([]Tool, error) {
	loadOnce.Do(func() { tools, loadErr = Parse(catalogJSON) })
	return tools, loadErr
}

// Lookup returns the named tool.
func Lookup(name string) (Tool, bool) {
	all, err := Tools()
	if err != nil {
		return Tool{}, false
	}
	for _, tool := range all {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

// Parse decodes and checks a catalog document.
func Parse(data []byte) ([]Tool, error) {
	var parsed []Tool
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("mcp catalog: %w", err)
	}
	seen := make(map[string]bool, len(parsed))
	for _, tool := range parsed {
		if tool.Name == "" || len(tool.Command) == 0 || len(tool.InputSchema) == 0 || tool.TimeoutSeconds <= 0 || tool.Toolset == "" {
			return nil, fmt.Errorf("mcp catalog: tool %q lacks a name, command, input schema, toolset or timeout", tool.Name)
		}
		if seen[tool.Name] {
			return nil, fmt.Errorf("mcp catalog: tool %q is listed twice", tool.Name)
		}
		if tool.ReadOnly && (tool.Destructive || tool.OpenWorld) {
			return nil, fmt.Errorf("mcp catalog: tool %q is read-only but destructive or open-world", tool.Name)
		}
		seen[tool.Name] = true
	}
	return parsed, nil
}
