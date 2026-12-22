// Package mcpcatalog is Paperboat's MCP server for AI agents: one list of tools with one implementation each. `pb mcp`
// serves them over the person's own pb sign-in, the server's hosted endpoint over the agent's OAuth authorization, so an
// agent sees the same names, inputs and answers wherever it connects. Tools that need the person's computer (exec, files)
// are defined by `pb mcp` itself with the same New.
//
// Prior art: Coder keeps one typed tool list for its local and remote server (codersdk/toolsdk); GitHub's server groups
// tools in toolsets, filters them by flag and has a read-only switch that always wins (github-mcp-server pkg/inventory).
package mcpcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// Kind is how much a tool may do. The MCP annotations and the hosted permission check both follow from it, so a tool
// cannot be shown as one thing and allowed as another.
type Kind int

const (
	// Read changes nothing.
	Read Kind = iota
	// Change changes something without losing anything.
	Change
	// Destroy deletes, overwrites or ends something.
	Destroy
)

// Tool is one MCP tool. Fields left out of New's caller are filled by it.
type Tool struct {
	Name, Title, Description string
	// Toolset is the area a tool belongs to: people choose what an agent may use by toolset.
	Toolset string
	Kind    Kind
	// Idempotent: the same call twice changes nothing more than once.
	Idempotent bool
	// OpenWorld: the tool reaches beyond Paperboat's own records (runs a program, opens something to other people).
	OpenWorld bool
	// Scope is the one API scope the tool needs beyond reading machines, previews and tunnels. The hosted server gives it
	// only to an agent the person allowed the toolset.
	Scope   string
	Timeout time.Duration

	schema   *jsonschema.Schema
	resolved *jsonschema.Resolved
	ask      func(json.RawMessage, Names) string
	run      func(context.Context, *Caller, json.RawMessage) (any, error)
}

// Caller is who a call runs as.
type Caller struct {
	// API sends one request to Paperboat's API as the person, in a workspace.
	API API
	// Workspace is used when the call names none.
	Workspace string
	// CreateTunnel makes a tunnel on this computer; nil when the server asks the named machine to (hosted).
	CreateTunnel func(context.Context, TunnelCreate) (map[string]any, error)
	// TerminalDetails asks the machines what their terminals show, by session, over Paperboat's private network; nil
	// when hosted: Paperboat's servers cannot read it.
	TerminalDetails func(context.Context, []string) map[string]terminaldetails.Session
	// About adds what only this server knows to the overview (this computer, the tools served).
	About map[string]any
}

// Workspace is the workspace every tool that reads or changes a workspace's records takes.
type Workspace struct {
	// Not named Workspace: the schema is made with Go's visibility rules, and the embedded struct would hide it.
	InWorkspace string `json:"workspace,omitempty" jsonschema:"personal or a team's ID from overview; the default is the person's current workspace"`
}

// New completes a tool with its typed input: the input schema comes from In's json and jsonschema tags, and enum gives
// the allowed values of a property (or of an array's items). ask returns why this exact call needs the person's own
// approval, or "" when it does not; nil never asks. It panics on a broken definition, which every test run would hit.
func New[In any](t Tool, enum map[string][]string, ask func(In, Names) string, run func(context.Context, *Caller, In) (any, error)) Tool {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("mcp tool %s: %v", t.Name, err))
	}
	for name, property := range schema.Properties {
		// An omitted list or value is left out, never null: some models fail on a union type.
		if len(property.Types) == 2 && property.Types[0] == "null" {
			property.Type, property.Types = property.Types[1], nil
		}
		values := enum[name]
		target := property
		if property.Type == "array" {
			limit := maxListInput
			property.MaxItems = &limit
			target = property.Items
		}
		for _, value := range values {
			target.Enum = append(target.Enum, value)
		}
	}
	for name := range enum {
		if schema.Properties[name] == nil {
			panic(fmt.Sprintf("mcp tool %s: enum for unknown input %s", t.Name, name))
		}
	}
	t.schema = schema
	if t.resolved, err = schema.Resolve(nil); err != nil {
		panic(fmt.Sprintf("mcp tool %s: %v", t.Name, err))
	}
	if t.Timeout == 0 {
		t.Timeout = time.Minute
	}
	decode := func(raw json.RawMessage) (in In, err error) {
		if err = json.Unmarshal(raw, &in); err != nil {
			err = fmt.Errorf("the arguments could not be read: %w", err)
		}
		return in, err
	}
	if ask != nil {
		t.ask = func(raw json.RawMessage, names Names) string {
			in, err := decode(raw)
			if err != nil {
				return err.Error()
			}
			why := ask(in, names)
			if team := names.c.Workspace; why != "" && schema.Properties["workspace"] != nil && team != "" && team != "personal" {
				why += " This is in " + names.team(team) + "."
			}
			return why
		}
	}
	t.run = func(ctx context.Context, c *Caller, raw json.RawMessage) (any, error) {
		in, err := decode(raw)
		if err != nil {
			return nil, err
		}
		return run(ctx, c, in)
	}
	return t
}

// maxListInput bounds every list argument.
const maxListInput = 50

// ReadOnly reports whether the tool changes nothing.
func (t Tool) ReadOnly() bool { return t.Kind == Read }

// MCP is the tool as the SDK lists it. Every hint is set: a missing destructiveHint or openWorldHint means true.
func (t Tool) MCP() *mcp.Tool {
	destructive := t.Kind == Destroy
	openWorld := t.OpenWorld
	return &mcp.Tool{Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.schema,
		Annotations: &mcp.ToolAnnotations{Title: t.Title, ReadOnlyHint: t.Kind == Read, DestructiveHint: &destructive,
			IdempotentHint: t.Idempotent || t.Kind == Read, OpenWorldHint: &openWorld}}
}

// Arguments checks raw arguments against the input schema (the SDK does not for tools added with Server.AddTool) and
// returns them in one canonical form, so two equal calls have equal bytes.
func (t Tool) Arguments(raw json.RawMessage) (json.RawMessage, error) {
	args := map[string]any{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &args); err != nil {
			return nil, fmt.Errorf("the arguments must be a JSON object: %w", err)
		}
	}
	// Some models send null for a value they leave out.
	for name, value := range args {
		if value == nil {
			delete(args, name)
		}
	}
	if err := t.resolved.Validate(args); err != nil {
		return nil, fmt.Errorf("the arguments are not valid: %w", err)
	}
	return json.Marshal(args)
}

// Ask says why this exact call needs the person's approval, or "". It is one line without hidden characters: the agent
// chose the names in it, and they must not be able to change how the question reads. c looks up what the call is about.
func (t Tool) Ask(ctx context.Context, c *Caller, arguments json.RawMessage) string {
	if t.ask == nil {
		return ""
	}
	scoped, err := c.scoped(arguments)
	if err != nil {
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, namesWait)
	defer cancel()
	return strings.Join(strings.Fields(Clean(t.ask(arguments, Names{ctx, scoped}))), " ")
}

// scoped is c in the workspace the call names.
func (c *Caller) scoped(arguments json.RawMessage) (*Caller, error) {
	var named Workspace
	if err := json.Unmarshal(arguments, &named); err != nil {
		return nil, err
	}
	out := *c
	if named.InWorkspace != "" {
		out.Workspace = named.InWorkspace
	}
	return &out, nil
}

// MaxQuestion bounds an approval question: a client cuts a long one, and what is cut cannot be approved.
const MaxQuestion = 1000

// Run runs the tool with arguments that passed Arguments and returns the text for the agent.
func (t Tool) Run(ctx context.Context, c *Caller, arguments json.RawMessage) (string, error) {
	scoped, err := c.scoped(arguments)
	if err != nil {
		return "", err
	}
	out, err := t.run(ctx, scoped, arguments)
	if err != nil {
		return "", err
	}
	return Render(out)
}

// Filter chooses which tools an agent sees: a smaller list keeps an agent's context free.
type Filter struct {
	ReadOnly bool
	Toolsets []string
	// Tools are names or globs (tunnel_*).
	Tools []string
}

// Select returns the tools f serves, or an error naming a toolset or pattern that matches nothing: a typo must not
// quietly serve nothing.
func (f Filter) Select(tools []Tool) ([]Tool, error) {
	known := Toolsets(tools)
	for _, name := range f.Toolsets {
		if !slices.Contains(known, name) {
			return nil, fmt.Errorf("there is no toolset %q; the toolsets are %s", name, strings.Join(known, ", "))
		}
	}
	matches := func(pattern, name string) bool { ok, _ := path.Match(pattern, name); return ok }
	for _, pattern := range f.Tools {
		if _, err := path.Match(pattern, ""); err != nil {
			return nil, fmt.Errorf("%q is not a valid tool name or pattern", pattern)
		}
		if !slices.ContainsFunc(tools, func(t Tool) bool { return matches(pattern, t.Name) }) {
			return nil, fmt.Errorf("no tool matches %q", pattern)
		}
	}
	var served []Tool
	for _, t := range tools {
		if f.ReadOnly && !t.ReadOnly() {
			continue
		}
		if len(f.Toolsets) > 0 && !slices.Contains(f.Toolsets, t.Toolset) {
			continue
		}
		if len(f.Tools) > 0 && !slices.ContainsFunc(f.Tools, func(p string) bool { return matches(p, t.Name) }) {
			continue
		}
		served = append(served, t)
	}
	if len(served) == 0 {
		return nil, fmt.Errorf("these options leave no tool to serve")
	}
	return served, nil
}

// Toolsets are the areas of tools, in order of first use.
func Toolsets(tools []Tool) []string {
	var names []string
	for _, t := range tools {
		if !slices.Contains(names, t.Toolset) {
			names = append(names, t.Toolset)
		}
	}
	return names
}

// Shared are the tools both servers have.
func Shared() []Tool {
	return slices.Concat([]Tool{overviewTool}, machineTools(), sessionTools(), linkTools(), networkTools(), workspaceTools())
}

// Request is one API request a tool makes. Path is built with Path, so no argument can reach another route.
type Request struct {
	Method, Path            string
	Query                   url.Values
	Body                    any
	IfMatch, IdempotencyKey string
}

// Answer is a successful API answer: the envelope's data and its version.
type Answer struct {
	ETag string
	Data json.RawMessage
}

// API sends a request in a workspace.
type API func(ctx context.Context, workspace string, request Request) (Answer, error)

// Error is an API refusal. Tools branch on Code.
type Error struct {
	Status        int
	Code, Message string
	// Problems are the single mistakes of a refused request (details.errors), when the API lists them.
	Problems any
}

func (e *Error) Error() string {
	switch {
	case e.Message == "":
		return fmt.Sprintf("Paperboat answered HTTP %d", e.Status)
	case e.Code == "":
		return e.Message
	}
	problems := ""
	if raw, err := json.Marshal(e.Problems); err == nil && e.Problems != nil {
		problems = ": " + cut(string(raw), 1000)
	}
	return e.Message + " (" + e.Code + ")" + problems
}

// Path joins escaped segments under /v1.
func Path(segments ...string) string {
	out := "/v1"
	for _, s := range segments {
		out += "/" + url.PathEscape(s)
	}
	return out
}

// reference checks a name or ID an agent gave before it is searched for or put in a path.
func reference(kind, value string) error {
	if value == "" || value != strings.TrimSpace(value) || len(value) > 256 || strings.ContainsAny(value, "\x00\r\n/\\") || value == "." || value == ".." {
		return fmt.Errorf("%q is not a valid %s", value, kind)
	}
	return nil
}

func (c *Caller) send(ctx context.Context, request Request, out any) error {
	answer, err := c.API(ctx, c.Workspace, request)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(answer.Data, out); err != nil {
		return fmt.Errorf("Paperboat's answer to %s could not be read: %w", request.Path, err)
	}
	return nil
}

func (c *Caller) get(ctx context.Context, out any, query url.Values, segments ...string) error {
	return c.send(ctx, Request{Method: http.MethodGet, Path: Path(segments...), Query: query}, out)
}

// isZero drops empty values from a row: an agent reads every byte.
func isZero(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Slice, reflect.Map, reflect.String:
		return v.Len() == 0
	}
	return false
}
