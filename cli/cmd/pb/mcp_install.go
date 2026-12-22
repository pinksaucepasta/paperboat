package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"
)

// `pb mcp install` registers `pb mcp` (stdio) with an AI client. Prior art: Coder writes the MCP entry into Claude
// Desktop's and Cursor's JSON files and keeps the other keys (~/ref/coder/cli/exp_mcp.go:57 and :243); Fly names the
// entry, replaces one of the same name and has a matching `remove` (~/ref/flyctl/internal/command/mcp/config.go:117,
// :545 and :613); OpenZiti passes --read-only/--tools through to the entry and runs the installed binary by absolute
// path (~/ref/ziti-mcp-server/internal/cmd/install.go:12).
//
// Client files (checked 2026-12-15):
//   - Claude Desktop: claude_desktop_config.json, key mcpServers; macOS ~/Library/Application Support/Claude,
//     Windows %APPDATA%\Claude, Linux ~/.config/Claude: https://modelcontextprotocol.io/quickstart/user
//   - Cursor: ~/.cursor/mcp.json, key mcpServers (the same path on every OS): ~/ref/coder/cli/exp_mcp.go:272
//   - VS Code: the profile's mcp.json, key servers, entries need "type": "stdio"; the file is <user data dir>/User/mcp.json
//     (~/.config/Code, ~/Library/Application Support/Code, %APPDATA%\Code):
//     https://code.visualstudio.com/docs/agents/reference/mcp-configuration
//   - Codex: ~/.codex/config.toml (CODEX_HOME moves it), one [mcp_servers.<name>] table with command and args:
//     https://developers.openai.com/codex/mcp
//   - Claude Code: `claude mcp add --scope user <name> -- <command> [args...]`, stored in ~/.claude.json under
//     mcpServers: https://code.claude.com/docs/en/mcp
const mcpInstallDefaultName = "paperboat"

var (
	mcpInstallName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	mcpInstallClient = []string{"claude-code", "claude-desktop", "cursor", "vscode", "codex"}

	// Test seams.
	mcpInstallExecutable = os.Executable
	mcpInstallLookPath   = exec.LookPath
	mcpInstallRun        = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
)

// mcpInstallWant is the command the client starts; nil means "remove the entry".
type mcpInstallWant struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type mcpInstallResult struct {
	Client  string   `json:"client"`
	Name    string   `json:"name"`
	Action  string   `json:"action"` // added, updated, unchanged, removed or not_installed
	DryRun  bool     `json:"dry_run"`
	Via     string   `json:"via"` // file or claude_cli
	Path    string   `json:"path,omitempty"`
	Access  string   `json:"access"` // read_only, write or destructive: what the agent may use
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Preview string   `json:"preview,omitempty"`
}

func mcpInstallCommand() *cobra.Command {
	var name string
	var dryRun, remove, readOnly, allowWrite, allowDestructive bool
	var toolsets, tools string
	command := &cobra.Command{
		Use:   "install <client>",
		Short: "Add the Paperboat MCP server to an AI agent",
		Long: `Add the local Paperboat MCP server (pb mcp) to an AI agent's configuration, so you do not edit its file by hand.
<client> is claude-code, claude-desktop, cursor, vscode or codex. The entry runs this pb by its absolute path, so the agent
does not depend on PATH, and keeps the --config you gave pb. Restart the agent afterwards.

The entry is named "paperboat" (--name changes it). Every other server and setting in the file stays. Running the command
again replaces the entry of the same name, so it is safe to repeat. A file that cannot be read or parsed is left alone and
named in the error. For claude-code, pb runs "claude mcp add --scope user" when the claude command is installed and edits
~/.claude.json otherwise. --dry-run prints the change and writes nothing. --remove deletes the entry; nothing else changes.

What the agent may do is set here, once, and pb mcp serves exactly that:
  (default)           read-only tools: list and show machines, teams, previews, tunnels and ENV names.
  --allow-write       also tools that change things (create, edit, rename, start, stop).
  --allow-destructive also tools that delete, overwrite, run programs, send files or expose things publicly. Each call
                      still asks you to approve it in the agent. Implies --allow-write.
  --read-only         only the read-only tools, whatever else is given.
--toolsets limits the tools to the named groups and --tools to the tool names that match its patterns.`,
		Example: "  pb mcp install claude-code\n  pb mcp install cursor --allow-write\n  pb mcp install vscode --allow-destructive --toolsets machines,files\n  pb --config ~/.config/pb-work.json mcp install codex --name paperboat-work\n  pb mcp install codex --dry-run\n  pb mcp install claude-desktop --remove",
		Args:    commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			client := args[0]
			if !slices.Contains(mcpInstallClient, client) {
				return usageError{err: fmt.Errorf("unknown client %q", client), publicMessage: "The client must be one of " + strings.Join(mcpInstallClient, ", ") + "."}
			}
			if !mcpInstallName.MatchString(name) {
				return usageError{err: errors.New("invalid --name"), publicMessage: "--name must be 1-64 letters, digits, - or _, starting with a letter or digit."}
			}
			exe, err := mcpInstallExecutable()
			if err != nil {
				return mcpInstallRefusal("pb could not find its own program path (%v). Run it from its installed location, then retry.", err)
			}
			want := &mcpInstallWant{Command: exe}
			if flag := command.Flags().Lookup("config"); flag != nil && flag.Changed {
				path, err := filepath.Abs(flag.Value.String()) // the agent starts pb from another directory
				if err != nil {
					return mcpInstallRefusal("The --config path %q cannot be made absolute (%v). Give a full path, then retry.", flag.Value.String(), err)
				}
				want.Args = append(want.Args, "--config="+path)
			}
			want.Args = append(want.Args, "mcp")
			switch {
			case readOnly:
				want.Args = append(want.Args, "--read-only")
			case allowDestructive:
				want.Args = append(want.Args, "--allow-destructive")
			case allowWrite:
				want.Args = append(want.Args, "--allow-write")
			}
			if toolsets != "" {
				want.Args = append(want.Args, "--toolsets="+toolsets)
			}
			if tools != "" {
				want.Args = append(want.Args, "--tools="+tools)
			}
			result, err := installMCP(command.Context(), client, name, want, remove, dryRun)
			if err != nil {
				return err
			}
			if wantsJSON(command) {
				return writeCLIJSON(command.OutOrStdout(), result)
			}
			return printMCPInstall(command.OutOrStdout(), result)
		},
	}
	command.Flags().StringVar(&name, "name", mcpInstallDefaultName, "name of the entry in the agent's configuration")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "print the change without writing it")
	command.Flags().BoolVar(&remove, "remove", false, "remove the entry instead of adding it")
	command.Flags().BoolVar(&allowWrite, "allow-write", false, "serve tools that change things")
	command.Flags().BoolVar(&allowDestructive, "allow-destructive", false, "serve tools that delete, overwrite, run programs, send files or expose things publicly (each call asks you first; implies --allow-write)")
	command.Flags().BoolVar(&readOnly, "read-only", false, "serve only the tools that change nothing, whatever else is given")
	command.Flags().StringVar(&toolsets, "toolsets", "", "serve only these comma-separated tool groups")
	command.Flags().StringVar(&tools, "tools", "", "serve only the tools matching these comma-separated names or patterns")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// mcpInstallRefusal reports something the user fixes; its message is shown as written.
func mcpInstallRefusal(format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}

func installMCP(ctx context.Context, client, name string, want *mcpInstallWant, remove, dryRun bool) (mcpInstallResult, error) {
	result := mcpInstallResult{Client: client, Name: name, DryRun: dryRun, Via: "file", Command: want.Command, Args: want.Args, Access: mcpAccess(want.Args)}
	if client == "claude-code" {
		if claude, err := mcpInstallLookPath("claude"); err == nil {
			return installMCPWithClaude(ctx, claude, result, remove)
		}
	}
	path, err := mcpInstallConfigPath(client)
	if err != nil {
		return result, mcpInstallRefusal("pb could not find your home directory (%v) to locate the %s configuration. Set HOME (USERPROFILE on Windows), then retry.", err, client)
	}
	result.Path = path
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, mcpInstallRefusal("Could not read %s (%v). Fix its permissions or move it, then retry; pb left it unchanged.", path, err)
	}
	var edit func([]byte, string, *mcpInstallWant) ([]byte, string, error)
	switch client {
	case "codex":
		edit, result.Preview = mcpEditTOML, mcpTOMLBlock(name, want)
	default:
		key := "mcpServers"
		if client == "vscode" {
			key = "servers"
		}
		typed := client == "vscode" || client == "claude-code" // VS Code requires "type"; Claude Code writes it too
		edit = func(data []byte, name string, want *mcpInstallWant) ([]byte, string, error) {
			return mcpEditJSON(data, key, typed, name, want)
		}
		result.Preview = mcpJSONPreview(key, typed, name, want)
	}
	if remove {
		want, result.Preview = nil, ""
	}
	out, action, err := edit(data, name, want)
	if err != nil {
		return result, mcpInstallRefusal("%s is not a file pb can edit safely: %v. Fix or remove it, then retry; pb left it unchanged.", path, err)
	}
	result.Action = action
	if action == "unchanged" || action == "not_installed" {
		result.Preview = ""
	}
	if action == "unchanged" || action == "not_installed" || dryRun {
		return result, nil
	}
	if err := mcpWriteFileAtomic(path, out); err != nil {
		return result, mcpInstallRefusal("Could not write %s (%v). Check the folder is writable and the disk has room, then retry; pb left the file as it was.", path, err)
	}
	result.Preview = ""
	return result, nil
}

func mcpInstallConfigPath(client string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch client {
	case "cursor":
		return filepath.Join(home, ".cursor", "mcp.json"), nil
	case "claude-code":
		return filepath.Join(home, ".claude.json"), nil
	case "codex":
		if dir := os.Getenv("CODEX_HOME"); dir != "" {
			return filepath.Join(dir, "config.toml"), nil
		}
		return filepath.Join(home, ".codex", "config.toml"), nil
	}
	config, err := os.UserConfigDir() // ~/.config, ~/Library/Application Support or %APPDATA%, as the two clients use
	if err != nil {
		return "", err
	}
	if client == "vscode" {
		return filepath.Join(config, "Code", "User", "mcp.json"), nil
	}
	return filepath.Join(config, "Claude", "claude_desktop_config.json"), nil
}

// installMCPWithClaude lets Claude Code write its own file. `claude mcp add` refuses a name that exists, so the
// entry is removed first (a failure there only means it was not there).
func installMCPWithClaude(ctx context.Context, claude string, result mcpInstallResult, remove bool) (mcpInstallResult, error) {
	result.Via = "claude_cli"
	removeArgs := []string{"mcp", "remove", "--scope", "user", result.Name}
	addArgs := append([]string{"mcp", "add", "--scope", "user", result.Name, "--", result.Command}, result.Args...)
	result.Action = "added"
	steps := [][]string{removeArgs, addArgs}
	if remove {
		result.Action, steps = "removed", [][]string{removeArgs}
	}
	if result.DryRun {
		for _, step := range steps {
			result.Preview += "claude " + strings.Join(mcpShellWords(step), " ") + "\n"
		}
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for i, step := range steps {
		output, err := mcpInstallRun(ctx, claude, step...)
		last := i == len(steps)-1
		if err != nil && last {
			if remove && bytes.Contains(bytes.ToLower(output), []byte("no mcp server found")) {
				result.Action = "not_installed"
				return result, nil
			}
			return result, mcpInstallRefusal("`claude mcp %s` failed (%v): %s. Run `claude mcp list` to check Claude Code, then retry.", step[1], err, strings.TrimSpace(boundedOutput(output)))
		}
	}
	return result, nil
}

func boundedOutput(output []byte) string {
	if len(output) > 400 {
		output = output[:400]
	}
	return string(output)
}

func mcpShellWords(words []string) []string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = word
		if word == "" || strings.ContainsAny(word, " \t\"'\\$`") {
			quoted[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(word) + `"`
		}
	}
	return quoted
}

func printMCPInstall(out io.Writer, result mcpInstallResult) error {
	where := result.Path
	if result.Via == "claude_cli" {
		where = "Claude Code (claude mcp)"
	}
	changes := result.Action == "added" || result.Action == "updated" || result.Action == "removed"
	var line string
	switch {
	case result.Action == "unchanged":
		line = fmt.Sprintf("The %q MCP server is already set up in %s (%s).", result.Name, result.Client, where)
	case result.Action == "not_installed":
		line = fmt.Sprintf("The %q MCP server is not in %s (%s). Nothing to remove.", result.Name, result.Client, where)
	case result.DryRun && result.Action == "removed":
		line = fmt.Sprintf("Dry run, nothing written. Would remove the %q MCP server from %s (%s).", result.Name, result.Client, where)
	case result.DryRun:
		line = fmt.Sprintf("Dry run, nothing written. Would %s the %q MCP server in %s (%s) as follows.", strings.TrimSuffix(result.Action, "ed"), result.Name, result.Client, where)
	case result.Action == "removed":
		line = fmt.Sprintf("Removed the %q MCP server from %s (%s).", result.Name, result.Client, where)
	default:
		line = fmt.Sprintf("Set up the %q MCP server in %s (%s).", result.Name, result.Client, where)
	}
	if _, err := fmt.Fprintln(out, line); err != nil {
		return err
	}
	if result.Preview != "" {
		if _, err := fmt.Fprintf(out, "\n%s\n", result.Preview); err != nil {
			return err
		}
	}
	if changes && result.Action != "removed" {
		if _, err := fmt.Fprintf(out, "%s\n", mcpAccessSummary[result.Access]); err != nil {
			return err
		}
	}
	if changes && !result.DryRun {
		_, err := fmt.Fprintf(out, "Restart %s to load the change.\n", result.Client)
		return err
	}
	return nil
}

var mcpAccessSummary = map[string]string{
	"read_only":   "The agent gets read-only tools: it can list and show, and change nothing. Reinstall with --allow-write to let it change things.",
	"write":       "The agent gets read and write tools. Tools that delete, overwrite, run programs, send files or expose things publicly are not served; --allow-destructive serves them.",
	"destructive": "The agent gets every tool. Tools that delete, overwrite, run programs, send files or expose things publicly still ask you in the agent before each call.",
}

// mcpAccess names what pb mcp will serve for these arguments: read-only unless a flag widens it, and --read-only wins.
func mcpAccess(args []string) string {
	switch {
	case slices.Contains(args, "--read-only"):
		return "read_only"
	case slices.Contains(args, "--allow-destructive"):
		return "destructive"
	case slices.Contains(args, "--allow-write"):
		return "write"
	}
	return "read_only"
}

// mcpWriteFileAtomic writes next to the file and renames over it, keeping the file's mode and following a symlink to
// the real file (dotfile managers link these). A new file is private: ~/.claude.json holds tokens.
func mcpWriteFileAtomic(path string, data []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".pb-mcp-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chmod(mode); err != nil && !errors.Is(err, os.ErrInvalid) { // Windows has no mode bits to set
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// mcpSameCommand is true when a stored entry already starts what want describes; other keys of the entry do not count.
func mcpSameCommand(command string, args []string, want *mcpInstallWant) bool {
	return command == want.Command && reflect.DeepEqual(append([]string(nil), args...), append([]string(nil), want.Args...))
}

// mcpEditJSON sets (want != nil) or removes the entry `name` under data[key] and returns the new file. Everything
// else in the file is kept as written. shortcut: top-level keys come back sorted and the file is re-indented, and a
// file with comments (VS Code accepts them) is refused as invalid; upgrade when someone needs byte-exact edits.
func mcpEditJSON(data []byte, key string, typed bool, name string, want *mcpInstallWant) ([]byte, string, error) {
	root := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &root); err != nil {
			return nil, "", fmt.Errorf("invalid JSON (%v)", err)
		}
		if root == nil { // the file holds `null`
			root = map[string]json.RawMessage{}
		}
	}
	servers := map[string]json.RawMessage{}
	if raw, ok := root[key]; ok {
		if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
			return nil, "", fmt.Errorf("%q is not an object of servers", key)
		}
	}
	existing, found := servers[name]
	action := "added"
	switch {
	case want == nil && !found:
		return data, "not_installed", nil
	case want == nil:
		delete(servers, name)
		action = "removed"
	default:
		if found {
			var old mcpInstallWant
			if err := json.Unmarshal(existing, &old); err == nil && mcpSameCommand(old.Command, old.Args, want) {
				return data, "unchanged", nil
			}
			action = "updated"
		}
		entry, err := json.Marshal(mcpJSONEntry(typed, want))
		if err != nil {
			return nil, "", err
		}
		servers[name] = entry
	}
	rawServers, err := json.Marshal(servers)
	if err != nil {
		return nil, "", err
	}
	root[key] = rawServers
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(root); err != nil {
		return nil, "", err
	}
	return out.Bytes(), action, nil
}

func mcpJSONEntry(typed bool, want *mcpInstallWant) map[string]any {
	entry := map[string]any{"command": want.Command, "args": want.Args}
	if typed {
		entry["type"] = "stdio"
	}
	return entry
}

func mcpJSONPreview(key string, typed bool, name string, want *mcpInstallWant) string {
	data, _ := json.MarshalIndent(map[string]any{key: map[string]any{name: mcpJSONEntry(typed, want)}}, "", "  ")
	return string(data) + "\n"
}

var mcpTOMLHeader = regexp.MustCompile(`^\s*\[\[?\s*(.*?)\s*\]\]?\s*(?:#.*)?$`)

// mcpTOMLTable reports the dotted key of a table header line, split into unquoted parts.
func mcpTOMLTable(line string) ([]string, bool) {
	match := mcpTOMLHeader.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
	if match == nil || !strings.HasPrefix(strings.TrimSpace(line), "[") {
		return nil, false
	}
	var parts []string
	var current strings.Builder
	var quote rune
	for _, r := range match[1] {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote = r
		case quote == 0 && r == '.':
			parts = append(parts, strings.TrimSpace(current.String()))
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}
	return append(parts, strings.TrimSpace(current.String())), true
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
	out.WriteByte('"')
	return out.String()
}

func mcpTOMLBlock(name string, want *mcpInstallWant) string {
	args := make([]string, len(want.Args))
	for i, arg := range want.Args {
		args[i] = mcpTOMLString(arg)
	}
	return "[mcp_servers." + name + "]\ncommand = " + mcpTOMLString(want.Command) + "\nargs = [" + strings.Join(args, ", ") + "]\n"
}

// mcpEditTOML sets or removes the [mcp_servers.<name>] table of Codex's config.toml, by editing only that table's
// lines so comments and layout elsewhere survive. The result is parsed again and must equal the old file with just
// that entry changed; otherwise the file is refused untouched.
func mcpEditTOML(data []byte, name string, want *mcpInstallWant) ([]byte, string, error) {
	var before, expected map[string]any
	if _, err := toml.Decode(string(data), &before); err != nil {
		return nil, "", fmt.Errorf("invalid TOML (%v)", err)
	}
	_, _ = toml.Decode(string(data), &expected)
	servers, _ := before["mcp_servers"].(map[string]any)
	if _, present := before["mcp_servers"]; present && servers == nil {
		return nil, "", errors.New(`"mcp_servers" is not a table`)
	}
	existing, found := servers[name].(map[string]any)
	action := "added"
	switch {
	case want == nil && servers[name] == nil:
		return data, "not_installed", nil
	case want == nil:
		action = "removed"
	case found:
		command, _ := existing["command"].(string)
		args, _ := existing["args"].([]any)
		strs := make([]string, 0, len(args))
		for _, arg := range args {
			if text, ok := arg.(string); ok {
				strs = append(strs, text)
			}
		}
		if mcpSameCommand(command, strs, want) && len(strs) == len(args) {
			return data, "unchanged", nil
		}
		action = "updated"
	case servers[name] != nil:
		action = "updated"
	}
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
	if want != nil {
		if text != "" {
			text += "\n\n"
		}
		text += mcpTOMLBlock(name, want)
	} else if text != "" {
		text += "\n"
	}
	// What the file must hold afterwards: the old content with this one entry replaced or gone.
	expectedServers, _ := expected["mcp_servers"].(map[string]any)
	if want == nil {
		delete(expectedServers, name)
	} else {
		if expectedServers == nil {
			expectedServers = map[string]any{}
		}
		list := make([]any, len(want.Args))
		for i, arg := range want.Args {
			list[i] = arg
		}
		expectedServers[name] = map[string]any{"command": want.Command, "args": list}
	}
	expected["mcp_servers"] = expectedServers
	var after map[string]any
	if _, err := toml.Decode(text, &after); err != nil {
		return nil, "", fmt.Errorf("the edited file would not be valid TOML (%v)", err)
	}
	if !reflect.DeepEqual(mcpDropEmptyServers(after), mcpDropEmptyServers(expected)) {
		return nil, "", errors.New("its [mcp_servers] layout is one pb cannot edit without changing other settings; add or remove the entry by hand")
	}
	return []byte(text), action, nil
}

func mcpDropEmptyServers(config map[string]any) map[string]any {
	if servers, ok := config["mcp_servers"].(map[string]any); ok && len(servers) == 0 {
		delete(config, "mcp_servers")
	}
	return config
}
