package mcpcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewServer is an MCP server with the given tools. handle runs one call of a tool. With search, the agent first sees
// only overview, tool_search and two runners, and looks up the rest: for clients that put every tool's description in
// the agent's context.
func NewServer(info *mcp.Implementation, instructions string, tools []Tool, search bool, handle func(Tool) mcp.ToolHandler) *mcp.Server {
	server := mcp.NewServer(info, &mcp.ServerOptions{
		Instructions: instructions + toolsetSentence(tools),
		// What a person's agent may use is theirs: no shared cache keeps it. The list never changes while a server runs.
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.CacheScope, c.TTLMs = "private", listTTL
		},
	})
	if !search {
		for _, tool := range tools {
			server.AddTool(tool.MCP(), handle(tool))
		}
		return server
	}
	for _, tool := range tools {
		if tool.Name == overviewTool.Name {
			server.AddTool(tool.MCP(), handle(tool))
		}
	}
	addSearch(server, tools, handle)
	return server
}

// listTTL is how long a client may keep the tool list, in milliseconds.
const listTTL = 5 * 60 * 1000

func toolsetSentence(tools []Tool) string {
	return " Tools here cover: " + strings.Join(Toolsets(tools), ", ") + "."
}

type searchInput struct {
	Query string `json:"query,omitempty" jsonschema:"words such as: pause tunnel; leave out to see every tool's name"`
}

type runInput struct {
	Tool      string         `json:"tool" jsonschema:"a tool name from tool_search"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"its arguments, as its input schema in tool_search says"`
}

// addSearch serves tools behind tool_search. Reading and changing have a runner each, so the client's own rules for
// read-only tools stay right (a single runner would have to be marked destructive, or lie).
func addSearch(server *mcp.Server, tools []Tool, handle func(Tool) mcp.ToolHandler) {
	search := New(Tool{Name: "tool_search", Title: "Find tools", Description: "Find the Paperboat tools for a task, with their input schemas. Run one with run_read_tool or run_change_tool."}, nil, nil,
		func(_ context.Context, _ *Caller, in searchInput) (any, error) {
			return searchTools(tools, in.Query), nil
		})
	server.AddTool(search.MCP(), func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		arguments, err := search.Arguments(request.Params.Arguments)
		if err != nil {
			return ErrorResult(err.Error()), nil
		}
		text, err := search.Run(ctx, &Caller{}, arguments)
		if err != nil {
			return ErrorResult(err.Error()), nil
		}
		return TextResult(text), nil
	})
	runner := func(name, title, description string, kind Kind, accepts func(Tool) bool) {
		if !slices.ContainsFunc(tools, accepts) {
			return
		}
		run := New(Tool{Name: name, Title: title, Description: description, Kind: kind, OpenWorld: kind != Read}, nil, nil,
			func(context.Context, *Caller, runInput) (any, error) { return nil, nil })
		server.AddTool(run.MCP(), func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			arguments, err := run.Arguments(request.Params.Arguments)
			if err != nil {
				return ErrorResult(err.Error()), nil
			}
			var in runInput
			if err := json.Unmarshal(arguments, &in); err != nil {
				return ErrorResult(err.Error()), nil
			}
			i := slices.IndexFunc(tools, func(t Tool) bool { return t.Name == in.Tool })
			if i < 0 {
				return ErrorResult(fmt.Sprintf("there is no tool %q; tool_search finds them", in.Tool)), nil
			}
			if !accepts(tools[i]) {
				return ErrorResult(fmt.Sprintf("%s runs with the other runner: run_read_tool is for tools that change nothing, run_change_tool for the rest", in.Tool)), nil
			}
			raw, err := json.Marshal(in.Arguments)
			if err != nil {
				return ErrorResult(err.Error()), nil
			}
			inner, params := *request, *request.Params
			params.Name, params.Arguments = in.Tool, raw
			inner.Params = &params
			return handle(tools[i])(ctx, &inner)
		})
	}
	runner("run_read_tool", "Run a tool that only reads", "Run a tool from tool_search that is marked read_only.", Read, Tool.ReadOnly)
	runner("run_change_tool", "Run a tool that changes something", "Run a tool from tool_search that is not marked read_only.", Destroy, func(t Tool) bool { return !t.ReadOnly() })
}

// searchTools ranks tools by how many of the query's words they hold; a name counts double. No query lists every name.
func searchTools(tools []Tool, query string) any {
	words := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 {
		names := map[string][]string{}
		for _, t := range tools {
			names[t.Toolset] = append(names[t.Toolset], t.Name)
		}
		return row{"tools": names}
	}
	type hit struct {
		tool  Tool
		score int
	}
	var hits []hit
	for _, t := range tools {
		score := 0
		name, rest := strings.ToLower(t.Name), strings.ToLower(t.Title+" "+t.Description+" "+t.Toolset)
		for _, word := range words {
			word = strings.TrimSuffix(word, "s")
			if strings.Contains(name, word) {
				score += 2
			}
			if strings.Contains(rest, word) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, hit{t, score})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return b.score - a.score })
	found := []row{}
	for _, h := range hits[:min(len(hits), 5)] {
		found = append(found, row{"name": h.tool.Name, "description": h.tool.Description, "read_only": h.tool.ReadOnly(), "input_schema": h.tool.schema})
	}
	return row{"tools": found}
}

// TextResult is a successful call's result.
func TextResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// ErrorResult is a failed call's result: the agent reads why and can correct itself.
func ErrorResult(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: Clean(cut(message, maxTextBytes))}}}
}

// InputSchema is the JSON Schema of the tool's input.
func (t Tool) InputSchema() any { return t.schema }
