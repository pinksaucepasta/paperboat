package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The MCP catalog (shared/mcpcatalog/catalog.json) is generated from the pb command tree: this file is the only place
// that decides which commands are tools. Prior art: OpenZiti's ziti-mcp-server generates its tools from the management
// API definition and splits read-only from mutating tools (~/ref/ziti-mcp-server/internal/tools/filter.go); NetBird
// fails CI when its catalog drifts from the API (netbird management/internals/modules/mcpapi).
//
// Never in the list, and why: anything interactive or unbounded (terminal, connect, ssh/scp/sftp/rsync, session attach,
// join, `access`, tunnel --watch/--follow), browser sign-in (auth login/logout), prompts that need a TTY (env init,
// unlock, password, recover, reset), install/pair/setup/uninstall/update/service/daemon, and commands that print a
// secret once (api-token create, recipe create/rotate): an agent's transcript is not a place for a secret.

// The annotations decide each tool's tier (mcpcatalog.Tool.Tier): read-only tools run freely, writes run when the
// person allowed writes, and destructive or open-world tools also need the person's approval on every call.
const (
	roMeta    = 1 << iota // changes nothing and sends nothing off the machine
	destruct              // deletes, revokes or overwrites something
	idem                  // repeating it with the same input changes nothing more
	openWorld             // runs a program, sends local files off the machine, exposes something publicly or contacts a person
	hosted                // the hosted MCP endpoint serves it too (LocalOnly=false)
)

// mcpToolsets maps a command's first word to its toolset: the areas people and agents choose tools by.
var mcpToolsets = map[string]string{
	"machine": "machines", "port": "machines", "preview": "previews", "tunnel": "tunnels", "team": "teams",
	"session": "sessions", "recordings": "sessions", "domain": "domains", "env": "env", "policy": "policy",
	"send": "files", "exec": "exec", "api-token": "account", "auth": "account", "status": "account",
	"version": "account", "environments": "account", "config": "account", "recipe": "account", "relay": "diagnostics",
	"ping": "diagnostics", "doctor": "diagnostics",
}

// mcpApprovalNote is in the description of every risky tool (mcpcatalog.TierRisky). Notes stay short: every tool's
// description is sent to the model in every session.
const mcpApprovalNote = "Asks the person to approve every call; the agent cannot approve."

// mcpLocalOnlyNote ends the description of every tool the hosted endpoint does not offer.
const mcpLocalOnlyNote = "Local only: not offered by the hosted server."

// mcpBriefMax bounds the part of a command's long help that goes into a tool description.
const mcpBriefMax = 280

type mcpEntry struct {
	path    string // command path, e.g. "machine list"
	meta    int
	timeout int      // seconds
	omit    []string // flags left out of the input schema
	require []string // arguments or flags the schema requires although cobra does not
}

// mcpAlwaysOmitted are the root flags: the server supplies --json, --no-customization and (from `pb --config`
// and `pb --server`) config and server; --json also exists as a local flag on many commands.
// yes is never an input: `pb mcp` adds --yes itself after the person approved the call (an agent-set yes approves nothing).
var mcpAlwaysOmitted = map[string]bool{"config": true, "server": true, "json": true, "no-customization": true, "help": true, "yes": true}

// mcpOmitAll: `session close|delete` without a session opens a chooser on the process stdin, so the session is required and "all" is not offered.
var mcpOmitAll = []string{"all"}

const (
	mcpRead  = roMeta | idem
	mcpQuick = 120 // seconds: most calls are one API round trip
)

var mcpAllowlist = []mcpEntry{
	// Read-only.
	{path: "version", meta: mcpRead, timeout: mcpQuick, omit: []string{"workspace"}},
	{path: "status", meta: mcpRead, timeout: mcpQuick, omit: []string{"workspace"}},
	{path: "auth status", meta: mcpRead, timeout: mcpQuick},
	{path: "machine list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "environments", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "preview list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "preview status", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "tunnel list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "tunnel show", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "tunnel status", meta: mcpRead | hosted, timeout: mcpQuick, omit: []string{"watch", "interval"}},
	{path: "tunnel logs", meta: mcpRead | hosted, timeout: mcpQuick, omit: []string{"follow", "interval"}},
	{path: "tunnel doctor", meta: mcpRead, timeout: 300, omit: []string{"bundle", "bundle-max-bytes", "write-bundle"}},
	{path: "tunnel route list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "tunnel domain list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "tunnel policy list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "tunnel policy get", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "team list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "team get", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "team invitations", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "team activity", meta: mcpRead, timeout: mcpQuick},
	{path: "team machine requests", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "session list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "recordings list", meta: mcpRead, timeout: mcpQuick},
	{path: "api-token list", meta: mcpRead, timeout: mcpQuick},
	{path: "domain list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "domain show", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "env list", meta: mcpRead, timeout: mcpQuick},
	{path: "env names", meta: mcpRead, timeout: mcpQuick},
	{path: "env vault list", meta: mcpRead, timeout: mcpQuick},
	{path: "port name list", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "policy get", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "policy versions", meta: mcpRead | hosted, timeout: mcpQuick},
	{path: "policy explain", meta: mcpRead | hosted, timeout: mcpQuick, omit: []string{"file"}}, // --file uploads a local file
	{path: "config status", meta: mcpRead, timeout: mcpQuick},
	{path: "send list", meta: mcpRead, timeout: mcpQuick, require: []string{"on"}},
	{path: "send status", meta: mcpRead, timeout: mcpQuick, require: []string{"on"}},
	{path: "relay list", meta: mcpRead, timeout: mcpQuick},
	{path: "ping", meta: mcpRead, timeout: 300},
	{path: "doctor", meta: mcpRead, timeout: 300, omit: []string{"repair", "workspace"}},
	{path: "recipe list", meta: mcpRead, timeout: mcpQuick},
	{path: "recipe show", meta: mcpRead, timeout: mcpQuick},

	// Change something, do not delete it.
	{path: "machine rename", meta: idem | hosted, timeout: mcpQuick},
	{path: "machine availability", meta: idem | hosted, timeout: mcpQuick, require: []string{"mode"}},
	// The route tools stay local: their request body is built by CLI-only logic (origin, TLS pin, rewrite rules) and
	// --tls-ca reads a local file; a hosted copy would diverge from the pb command.
	{path: "tunnel rename", meta: idem | hosted, timeout: 600},
	{path: "tunnel pause", meta: idem | hosted, timeout: 600},
	{path: "session rename", meta: idem | hosted, timeout: mcpQuick},

	// Risky: expose publicly, contact a person, send local files, run a program, overwrite.
	{path: "tunnel create", meta: openWorld, timeout: 600}, // public by default; may publish a local socket
	{path: "tunnel extend", meta: openWorld | idem | hosted, timeout: 600, require: []string{"duration"}},
	{path: "tunnel resume", meta: openWorld | idem | hosted, timeout: 600},
	{path: "tunnel route add", meta: openWorld, timeout: 600},
	{path: "tunnel route update", meta: openWorld | destruct | idem, timeout: 600},
	{path: "team invite", meta: openWorld | hosted, timeout: mcpQuick},
	// The value comes from a file the user names, never through the agent: ENV values stay out of transcripts.
	{path: "env set", meta: openWorld | destruct | idem, timeout: mcpQuick, omit: []string{"value-stdin"}, require: []string{"value-file"}},
	{path: "send", meta: openWorld, timeout: 1800, require: []string{"to"}},
	{path: "exec", meta: openWorld | destruct, timeout: 1800, omit: []string{"pty", "record"}},

	// Delete or revoke.
	{path: "machine revoke", meta: destruct | hosted, timeout: mcpQuick},
	{path: "preview stop", meta: destruct | idem | hosted, timeout: mcpQuick},
	{path: "preview delete", meta: destruct | idem | hosted, timeout: mcpQuick},
	{path: "tunnel delete", meta: destruct | idem | hosted, timeout: 600},
	{path: "tunnel stop", meta: destruct | idem | hosted, timeout: mcpQuick},
	{path: "tunnel route remove", meta: destruct | idem | hosted, timeout: 600},
	{path: "tunnel domain remove", meta: destruct | idem | hosted, timeout: 600},
	{path: "session close", meta: destruct | idem | hosted, timeout: mcpQuick, omit: mcpOmitAll, require: []string{"session"}},
	{path: "session delete", meta: destruct | idem | hosted, timeout: mcpQuick, omit: mcpOmitAll, require: []string{"session"}},
	{path: "domain remove", meta: destruct | idem | hosted, timeout: mcpQuick},
	{path: "env unset", meta: destruct | idem, timeout: mcpQuick},
	{path: "send cancel", meta: destruct | idem, timeout: mcpQuick, require: []string{"on"}},
}

var (
	mcpPositional = regexp.MustCompile(`^(<[^<>]+>|\[[^\[\]]+\])(\.\.\.)?$`)
	mcpIdentifier = regexp.MustCompile(`[^a-z0-9]+`)
)

// mcpUseTokens splits a cobra Use line after the command name into top-level words ("[<port> [http|https]]" stays whole).
func mcpUseTokens(use string) []string {
	var tokens []string
	depth, start := 0, -1
	for i, r := range use {
		switch {
		case r == '[' || r == '<':
			depth++
		case r == ']' || r == '>':
			depth--
		}
		if r == ' ' && depth == 0 {
			if start >= 0 {
				tokens = append(tokens, use[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		tokens = append(tokens, use[start:])
	}
	if len(tokens) > 0 {
		tokens = tokens[1:] // the command's own name
	}
	return tokens
}

// mcpName is a property name: lower snake_case.
func mcpName(word string) string {
	return strings.Trim(mcpIdentifier.ReplaceAllString(strings.ToLower(word), "_"), "_")
}

type mcpProperty = map[string]any

func mcpFlagSchema(path string, flag *pflag.Flag) (mcpProperty, error) {
	description := flag.Usage
	switch flag.Value.Type() {
	case "string":
		return mcpProperty{"type": "string", "description": description}, nil
	case "bool":
		return mcpProperty{"type": "boolean", "description": description}, nil
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return mcpProperty{"type": "integer", "description": description}, nil
	case "float32", "float64":
		return mcpProperty{"type": "number", "description": description}, nil
	case "duration":
		return mcpProperty{"type": "string", "description": description + " (a duration such as 30s or 10m)"}, nil
	case "stringArray", "stringSlice":
		return mcpProperty{"type": "array", "items": mcpProperty{"type": "string"}, "description": description}, nil
	}
	return nil, fmt.Errorf("pb %s --%s has flag type %q: omit it in mcpAllowlist or teach mcpFlagSchema the type", path, flag.Name, flag.Value.Type())
}

// mcpGenerate turns the allowlist into catalog tools by walking a fresh command tree.
func mcpGenerate(root *cobra.Command, allowlist []mcpEntry) ([]mcpcatalog.Tool, error) {
	var tools []mcpcatalog.Tool
	for _, entry := range allowlist {
		command, _, err := root.Find(strings.Fields(entry.path))
		if err != nil || command == nil || command.CommandPath() != "pb "+entry.path {
			return nil, fmt.Errorf("mcpAllowlist: there is no command `pb %s`", entry.path)
		}
		if !command.Runnable() || command.Hidden {
			return nil, fmt.Errorf("mcpAllowlist: `pb %s` is hidden or has nothing to run", entry.path)
		}
		toolset := mcpToolsets[strings.Fields(entry.path)[0]]
		if toolset == "" {
			return nil, fmt.Errorf("mcpAllowlist: `pb %s` has no toolset in mcpToolsets", entry.path)
		}
		tool := mcpcatalog.Tool{
			Name:           strings.NewReplacer(" ", "_", "-", "_").Replace(entry.path),
			Toolset:        toolset,
			Title:          command.Short,
			Command:        strings.Fields(entry.path),
			ReadOnly:       entry.meta&roMeta != 0,
			Destructive:    entry.meta&destruct != 0,
			Idempotent:     entry.meta&idem != 0,
			OpenWorld:      entry.meta&openWorld != 0,
			LocalOnly:      entry.meta&hosted == 0,
			TimeoutSeconds: entry.timeout,
		}
		properties, required := map[string]mcpProperty{}, []string{}
		add := func(name string, property mcpProperty, mandatory bool) error {
			if _, clash := properties[name]; clash {
				return fmt.Errorf("pb %s: argument or flag name %q is used twice (rename the argument in the Use line or omit the flag)", entry.path, name)
			}
			properties[name] = property
			if mandatory {
				required = append(required, name)
			}
			return nil
		}
		dash := false
		useTokens := mcpUseTokens(command.Use)
		for i := 0; i < len(useTokens); i++ {
			token := useTokens[i]
			switch {
			case token == "--":
				dash = true
			case strings.HasPrefix(token, "--"), strings.HasPrefix(token, "-") && len(token) == 2:
				if i+1 < len(useTokens) && strings.HasPrefix(useTokens[i+1], "<") {
					i++ // a flag's value, documented in the Use line
				}
			case token == "[flags]" || token == "[command]":
			case mcpPositional.MatchString(token):
				// Both <path>... and <argv...> mean one or more.
				variadic := strings.HasSuffix(token, "...") || strings.HasSuffix(token, "...>") || strings.HasSuffix(token, "...]")
				mandatory := strings.HasPrefix(token, "<")
				name := mcpName(strings.TrimSuffix(token, "..."))
				property := mcpProperty{"type": "string", "description": "Positional argument " + strings.TrimSuffix(token, "...") + " of pb " + entry.path + "."}
				if variadic {
					property = mcpProperty{"type": "array", "items": mcpProperty{"type": "string"}, "description": "Positional arguments " + strings.TrimSuffix(token, "...") + " of pb " + entry.path + "."}
					if mandatory {
						property["minItems"] = 1
					}
				}
				if err := add(name, property, mandatory); err != nil {
					return nil, err
				}
				if dash {
					tool.DashArgs = name
				} else {
					tool.Args = append(tool.Args, name)
				}
			default:
				return nil, fmt.Errorf("pb %s: cannot read %q in the Use line %q", entry.path, token, command.Use)
			}
		}
		command.InheritedFlags() // merges the parents' persistent flags into command.Flags()
		var flagErr error
		command.Flags().VisitAll(func(flag *pflag.Flag) {
			if flag.Hidden || mcpAlwaysOmitted[flag.Name] || containsString(entry.omit, flag.Name) || flagErr != nil {
				return
			}
			property, err := mcpFlagSchema(entry.path, flag)
			if err != nil {
				flagErr = err
				return
			}
			if strings.Contains(flag.Name, "_") {
				flagErr = fmt.Errorf("pb %s --%s: flag names with '_' cannot map back from input names", entry.path, flag.Name)
				return
			}
			_, cobraRequired := flag.Annotations[cobra.BashCompOneRequiredFlag]
			flagErr = add(strings.ReplaceAll(flag.Name, "-", "_"), property, cobraRequired)
		})
		if flagErr != nil {
			return nil, flagErr
		}
		for _, name := range entry.omit {
			if command.Flags().Lookup(name) == nil {
				return nil, fmt.Errorf("pb %s: omitted flag --%s does not exist", entry.path, name)
			}
		}
		for _, name := range entry.require { // an input (argument or flag) the schema requires although cobra does not
			key := strings.ReplaceAll(name, "-", "_")
			if _, ok := properties[key]; !ok {
				return nil, fmt.Errorf("pb %s: required --%s is not an input", entry.path, name)
			}
			if !containsString(required, key) {
				required = append(required, key)
			}
		}
		sort.Strings(required)
		schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		encoded, err := mcpJSON(schema, "")
		if err != nil {
			return nil, err
		}
		tool.InputSchema = bytes.TrimSpace(encoded)
		tool.Description = command.Short
		if brief := mcpBrief(command.Long); brief != "" && brief != command.Short {
			tool.Description += "\n\n" + brief
		}
		if command.Flags().Lookup("yes") != nil && tool.Tier() != mcpcatalog.TierRisky {
			return nil, fmt.Errorf("pb %s asks for confirmation (--yes) but is not marked destructive or open-world", entry.path)
		}
		if tool.Tier() == mcpcatalog.TierRisky {
			tool.Description += "\n\n" + mcpApprovalNote
		}
		if tool.LocalOnly {
			tool.Description += "\n\n" + mcpLocalOnlyNote
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

// mcpBrief is the first paragraph of a command's long help, at most mcpBriefMax bytes, cut at a sentence. The rest
// (examples, tables, long explanations) would cost the agent tokens in every session; each flag carries its own text.
func mcpBrief(long string) string {
	paragraph, _, _ := strings.Cut(strings.TrimSpace(long), "\n\n")
	text := strings.Join(strings.Fields(paragraph), " ")
	if len(text) <= mcpBriefMax {
		return text
	}
	cut := strings.ToValidUTF8(text[:mcpBriefMax], "")
	if i := strings.LastIndex(cut, ". "); i > 0 {
		return cut[:i+1]
	}
	return strings.TrimSpace(cut) + "…"
}

// mcpJSON encodes without HTML escaping, so descriptions with <machine> stay readable.
func mcpJSON(value any, indent string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if indent != "" {
		encoder.SetIndent("", indent)
	}
	err := encoder.Encode(value)
	return out.Bytes(), err
}

const mcpCatalogFile = "../../../shared/mcpcatalog/catalog.json"

// TestMCPCatalogCurrent keeps shared/mcpcatalog/catalog.json equal to what the command tree and mcpAllowlist generate.
// It runs on Linux only: help text may differ per platform, the catalog is one file.
func TestMCPCatalogCurrent(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the catalog is generated on Linux")
	}
	tools, err := mcpGenerate(newRootCommand(), mcpAllowlist)
	if err != nil {
		t.Fatal(err)
	}
	want, err := mcpJSON(tools, "  ")
	if err != nil {
		t.Fatal(err)
	}
	path, _ := filepath.Abs(mcpCatalogFile)
	if os.Getenv("PB_MCP_CATALOG_UPDATE") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(have, want) {
		t.Fatalf("shared/mcpcatalog/catalog.json is out of date with the pb commands and mcpAllowlist (cli/cmd/pb/mcp_catalog_test.go).\n"+
			"Regenerate it from cli/ with:\n  PB_MCP_CATALOG_UPDATE=1 go test ./cmd/pb -run TestMCPCatalogCurrent\nand commit the file. (read error: %v)", err)
	}
}

// TestMCPCatalogToolsRunOnEveryPlatform checks the catalog against this platform's command tree: every tool's command
// and flags exist (a platform without one would serve a tool that cannot run).
func TestMCPCatalogToolsRunOnEveryPlatform(t *testing.T) {
	tools, err := mcpcatalog.Tools()
	if err != nil {
		t.Fatal(err)
	}
	root := newRootCommand()
	for _, tool := range tools {
		command, _, err := root.Find(tool.Command)
		if err != nil || command == nil || command.CommandPath() != "pb "+strings.Join(tool.Command, " ") {
			t.Errorf("tool %s: no command `pb %s` on %s", tool.Name, strings.Join(tool.Command, " "), runtime.GOOS)
			continue
		}
		command.InheritedFlags()
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		positional := map[string]bool{tool.DashArgs: true}
		for _, name := range tool.Args {
			positional[name] = true
		}
		for name := range schema.Properties {
			if !positional[name] && command.Flags().Lookup(strings.ReplaceAll(name, "_", "-")) == nil {
				t.Errorf("tool %s: input %q is not a flag of `pb %s` on %s", tool.Name, name, strings.Join(tool.Command, " "), runtime.GOOS)
			}
		}
	}
}

func TestMCPCatalogPolicy(t *testing.T) {
	tools, err := mcpcatalog.Tools()
	if err != nil {
		t.Fatal(err)
	}
	hostedTools := map[string]bool{}
	for _, entry := range mcpAllowlist {
		if entry.meta&hosted != 0 {
			hostedTools[strings.NewReplacer(" ", "_", "-", "_").Replace(entry.path)] = true
		}
	}
	// What the security review found unmarked: each of these sends local data off the machine, exposes something
	// publicly, contacts a person, runs a program, deletes or overwrites, so every call needs the person's approval.
	mustBeRisky := []string{"send", "exec", "tunnel_create", "tunnel_route_add", "tunnel_route_update", "tunnel_resume",
		"team_invite", "env_set", "env_unset", "preview_stop", "preview_delete", "tunnel_stop", "send_cancel", "machine_revoke"}
	byName := map[string]mcpcatalog.Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, name := range mustBeRisky {
		if tool, ok := byName[name]; !ok || tool.Tier() != mcpcatalog.TierRisky || !strings.Contains(tool.Description, mcpApprovalNote) {
			t.Errorf("tool %s must be risky (destructive or open-world) and say it needs approval", name)
		}
	}
	var exec map[string]any
	if err := json.Unmarshal(byName["exec"].InputSchema, &exec); err != nil {
		t.Fatal(err)
	}
	if argv, _ := exec["properties"].(map[string]any)["argv"].(map[string]any); argv["type"] != "array" {
		t.Errorf("exec argv must be an array of words, got %v", argv)
	}
	for _, tool := range tools {
		if tool.Toolset == "" {
			t.Errorf("tool %s has no toolset", tool.Name)
		}
		if tool.LocalOnly == hostedTools[tool.Name] {
			t.Errorf("tool %s: LocalOnly=%v, but the hosted endpoint serves exactly %v", tool.Name, tool.LocalOnly, hostedTools)
		}
		if tool.LocalOnly != strings.HasSuffix(tool.Description, mcpLocalOnlyNote) {
			t.Errorf("tool %s: a local-only tool's description ends with the local-only note, and no other does", tool.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema["additionalProperties"] != false {
			t.Errorf("tool %s: input schema must be closed", tool.Name)
		}
		properties, _ := schema["properties"].(map[string]any)
		for _, banned := range []string{"config", "server", "json", "no_customization", "confirm", "yes", "repair"} {
			if properties[banned] != nil {
				t.Errorf("tool %s: %q must not be an input", tool.Name, banned)
			}
		}
		// A read-only tool never reads a local file to upload it (policy explain --file did).
		for name := range properties {
			if tool.Tier() == mcpcatalog.TierRead && (strings.Contains(name, "file") || strings.Contains(name, "path") || strings.Contains(name, "dir") || strings.Contains(name, "bundle")) {
				t.Errorf("read-only tool %s takes %q, which names a local file", tool.Name, name)
			}
		}
	}
}

func TestMCPUseTokens(t *testing.T) {
	for use, want := range map[string]string{
		"exec <machine> [flags] -- <argv...>":        "<machine>|[flags]|--|<argv...>",
		"send <path>... --to <machine>":              "<path>...|--to|<machine>",
		"front-desk <machine> [<port> [http|https]]": "<machine>|[<port> [http|https]]",
		"list": "",
	} {
		if got := strings.Join(mcpUseTokens(use), "|"); got != want {
			t.Errorf("mcpUseTokens(%q) = %q, want %q", use, got, want)
		}
	}
}

func TestMCPGeneratorRefusesClashesAndUnknownCommands(t *testing.T) {
	if _, err := mcpGenerate(newRootCommand(), []mcpEntry{{path: "machine revoke", timeout: 1}}); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("a command that asks for confirmation was accepted without the risky tier: %v", err)
	}
	if _, err := mcpGenerate(newRootCommand(), []mcpEntry{{path: "no such command", timeout: 1}}); err == nil {
		t.Fatal("an unknown command was accepted")
	}
	mcpToolsets["thing"] = "machines"
	defer delete(mcpToolsets, "thing")
	root := &cobra.Command{Use: "pb"}
	clash := &cobra.Command{Use: "thing <team>", Run: func(*cobra.Command, []string) {}}
	clash.Flags().String("team", "", "team")
	root.AddCommand(clash)
	if _, err := mcpGenerate(root, []mcpEntry{{path: "thing", timeout: 1}}); err == nil || !strings.Contains(err.Error(), "used twice") {
		t.Fatalf("argument/flag clash error = %v", err)
	}
}

func TestMCPBriefIsTheFirstParagraphAndBounded(t *testing.T) {
	if got := mcpBrief("First line\nsecond line.\n\nSecond paragraph with examples."); got != "First line second line." {
		t.Errorf("brief = %q", got)
	}
	long := strings.Repeat("A sentence that goes on. ", 30)
	if got := mcpBrief(long); len(got) > mcpBriefMax || !strings.HasSuffix(got, ".") {
		t.Errorf("a long paragraph was not cut at a sentence within %d bytes: %d bytes", mcpBriefMax, len(got))
	}
	if got := mcpBrief(strings.Repeat("é", 400)); len(got) > mcpBriefMax+len("…") || !strings.HasSuffix(got, "…") {
		t.Errorf("a paragraph with no sentence end was not cut: %d bytes", len(got))
	}
	if mcpBrief("") != "" {
		t.Error("empty help gave a brief")
	}
}

// TestMCPDescriptionsStayShort: descriptions are sent to the model in every session, so their size is a budget.
func TestMCPDescriptionsStayShort(t *testing.T) {
	tools, err := mcpcatalog.Tools()
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, tool := range tools {
		total += len(tool.Description)
		if len(tool.Description) > 700 {
			t.Errorf("tool %s: description is %d bytes (limit 700): shorten its Short text or its first help paragraph", tool.Name, len(tool.Description))
		}
	}
	if total > 25000 {
		t.Errorf("all descriptions are %d bytes (limit 25000)", total)
	}
}
