package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// `pb mcp install` registers Paperboat with AI agents. Prior art: Fly edits each client's file in place and keeps
// comments and other settings (flyctl internal/command/setup/{clients,jsonmerge,tomlmerge,write}.go); Coder writes the
// same entries (coder cli/exp_mcp.go).

const mcpDefaultName = "paperboat"

// mcpEntry is what an agent is told to start (Command, Args) or to connect to (URL).
type mcpEntry struct {
	Command string
	Args    []string
	URL     string
}

// mcpAgent is one AI agent's configuration.
type mcpAgent struct {
	id, title string
	// path is its file for this OS user.
	path func(home, config string) string
	// keys lead to the object of servers in the file; toml files hold [mcp_servers.<name>] tables.
	keys []string
	toml bool
	// entry is a server as this agent writes it; nil for a hosted entry means the agent cannot connect to one.
	entry func(mcpEntry) map[string]any
	// next is what the person does afterwards.
	next string
}

func mcpLocalEntry(e mcpEntry) map[string]any {
	return map[string]any{"command": e.Command, "args": e.Args}
}

// mcpEntryAs is the common shape: command and args, or the URL under urlKey; typed adds "type".
func mcpEntryAs(urlKey, urlType string, typed bool) func(mcpEntry) map[string]any {
	return func(e mcpEntry) map[string]any {
		if e.URL != "" {
			entry := map[string]any{urlKey: e.URL}
			if urlType != "" {
				entry["type"] = urlType
			}
			return entry
		}
		entry := mcpLocalEntry(e)
		if typed {
			entry["type"] = "stdio"
		}
		return entry
	}
}

func mcpHome(parts ...string) func(string, string) string {
	return func(home, _ string) string { return filepath.Join(append([]string{home}, parts...)...) }
}

func mcpConfig(parts ...string) func(string, string) string {
	return func(_, config string) string { return filepath.Join(append([]string{config}, parts...)...) }
}

func mcpUnder(variable string, otherwise func(string, string) string, file string) func(string, string) string {
	return func(home, config string) string {
		if dir := os.Getenv(variable); dir != "" {
			return filepath.Join(dir, file)
		}
		return otherwise(home, config)
	}
}

// mcpAgents are the agents pb sets up, with where each keeps its servers (their own documentation, December 2026).
func mcpAgents() []mcpAgent {
	restart := "Restart it to load Paperboat."
	return []mcpAgent{
		{id: "claude-code", title: "Claude Code", path: mcpUnder("CLAUDE_CONFIG_DIR", mcpHome(".claude.json"), ".claude.json"), keys: []string{"mcpServers"}, entry: mcpEntryAs("url", "http", true), next: "Start a new session, or run /mcp in an open one."},
		{id: "claude-desktop", title: "Claude Desktop", path: mcpConfig("Claude", "claude_desktop_config.json"), keys: []string{"mcpServers"}, entry: func(e mcpEntry) map[string]any {
			if e.URL != "" {
				return nil
			}
			return mcpLocalEntry(e)
		}, next: restart},
		{id: "codex", title: "Codex", path: mcpUnder("CODEX_HOME", mcpHome(".codex", "config.toml"), "config.toml"), toml: true, entry: mcpEntryAs("url", "", false), next: "Start a new session."},
		{id: "cursor", title: "Cursor", path: mcpHome(".cursor", "mcp.json"), keys: []string{"mcpServers"}, entry: mcpEntryAs("url", "", false), next: "Turn Paperboat on in Cursor's MCP settings if it asks."},
		{id: "vscode", title: "VS Code", path: mcpConfig("Code", "User", "mcp.json"), keys: []string{"servers"}, entry: mcpEntryAs("url", "http", true), next: "Run \"MCP: List Servers\" in VS Code to start it."},
		{id: "gemini-cli", title: "Gemini CLI", path: mcpHome(".gemini", "settings.json"), keys: []string{"mcpServers"}, entry: mcpEntryAs("httpUrl", "", false), next: restart},
		{id: "windsurf", title: "Windsurf", path: mcpHome(".codeium", "windsurf", "mcp_config.json"), keys: []string{"mcpServers"}, entry: mcpEntryAs("serverUrl", "", false), next: restart},
		{id: "zed", title: "Zed", path: mcpZedPath, keys: []string{"context_servers"}, entry: mcpEntryAs("url", "", false), next: "Zed loads it at once."},
		{id: "opencode", title: "OpenCode", path: mcpOpenCodePath, keys: []string{"mcp", "servers"}, entry: func(e mcpEntry) map[string]any {
			if e.URL != "" {
				return map[string]any{"type": "remote", "url": e.URL}
			}
			return map[string]any{"type": "local", "command": append([]string{e.Command}, e.Args...)}
		}, next: restart},
		{id: "copilot-cli", title: "Copilot CLI", path: mcpHome(".copilot", "mcp-config.json"), keys: []string{"mcpServers"}, entry: func(e mcpEntry) map[string]any {
			entry := mcpEntryAs("url", "http", false)(e)
			if e.URL == "" {
				entry["type"] = "local"
			}
			entry["tools"] = []string{"*"}
			return entry
		}, next: restart},
	}
}

func mcpZedPath(home, config string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(config, "Zed", "settings.json")
	}
	return filepath.Join(home, ".config", "zed", "settings.json")
}

func mcpOpenCodePath(home, _ string) string {
	folder := filepath.Join(home, ".config", "opencode")
	if withComments := filepath.Join(folder, "opencode.jsonc"); fileExists(withComments) {
		return withComments
	}
	return filepath.Join(folder, "opencode.json")
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func mcpAgentIDs() string {
	var names []string
	for _, agent := range mcpAgents() {
		names = append(names, agent.id)
	}
	return strings.Join(names, ", ")
}

func mcpInstallCommand() *cobra.Command {
	var options mcpOptions
	var name string
	var dryRun, hosted bool
	command := &cobra.Command{
		Use:   "install <agent...>",
		Short: "Connect AI agents to Paperboat",
		Long: `Add Paperboat to the settings of one or more AI agents: ` + mcpAgentIDs() + `.

The change is one entry named "paperboat". Everything else in the file stays as it is, comments included, and a file pb
cannot edit safely is left alone. Running it again is safe. --dry-run shows the change and writes nothing;
pb mcp uninstall takes the entry out again.

The agent starts pb mcp on this computer and uses your pb sign-in. With --hosted it connects to Paperboat's server
instead and you sign in once in the browser: that works for agents that do not run on this computer, but has no
tools to run commands or read files. --read-only, --toolsets, --tools and --tool-search limit what the agent gets
(see pb mcp --help).`,
		Example: "  pb mcp install claude-code\n  pb mcp install codex cursor --read-only\n  pb mcp install vscode --toolsets machines,exec,files\n  pb mcp install claude-code --hosted\n  pb mcp install zed --dry-run",
		Args:    commandArgs(cobra.MinimumNArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			// The same check `pb mcp` makes, so a typo is found now and not when the agent starts.
			if _, err := (&mcpServer{}).build(options); err != nil {
				return usageError{err: err, publicMessage: "pb mcp install: " + err.Error() + "."}
			}
			entry, err := mcpWantedEntry(command, options, hosted)
			if err != nil {
				return err
			}
			return changeMCPAgents(command, args, name, &entry, dryRun)
		},
	}
	addMCPFilterFlags(command, &options)
	command.Flags().BoolVar(&hosted, "hosted", false, "connect to Paperboat's server instead of running pb mcp here")
	addMCPInstallFlags(command, &name, &dryRun)
	return command
}

func mcpUninstallCommand() *cobra.Command {
	var name string
	var dryRun bool
	command := &cobra.Command{
		Use:     "uninstall <agent...>",
		Short:   "Take Paperboat out of AI agents",
		Long:    `Remove the entry pb mcp install added from the settings of one or more AI agents: ` + mcpAgentIDs() + `. Everything else in the file stays as it is.`,
		Example: "  pb mcp uninstall claude-code\n  pb mcp uninstall codex cursor --dry-run",
		Args:    commandArgs(cobra.MinimumNArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			return changeMCPAgents(command, args, name, nil, dryRun)
		},
	}
	addMCPInstallFlags(command, &name, &dryRun)
	return command
}

func addMCPInstallFlags(command *cobra.Command, name *string, dryRun *bool) {
	command.Flags().StringVar(name, "name", mcpDefaultName, "name of the entry, to keep several (for example one per --config)")
	command.Flags().BoolVar(dryRun, "dry-run", false, "show the change without writing it")
	command.Flags().Bool("json", false, "print JSON")
}

// mcpInstallRefusal reports something the person fixes; its message is shown as written.
func mcpInstallRefusal(format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}

// mcpWantedEntry is the entry these flags ask for.
func mcpWantedEntry(command *cobra.Command, options mcpOptions, hosted bool) (mcpEntry, error) {
	if hosted {
		d, err := buildDeps(actionContext(command, nil))
		if err != nil {
			return mcpEntry{}, err
		}
		return mcpHostedEntry(d.cfg, options)
	}
	program, err := mcpProgram()
	if err != nil {
		return mcpEntry{}, mcpInstallRefusal("pb could not find its own program (%v). Run it from where it is installed.", err)
	}
	entry := mcpEntry{Command: program}
	for _, name := range []string{"config", "server", "workspace"} {
		flag := command.Flags().Lookup(name)
		if flag == nil || !flag.Changed {
			continue
		}
		value := flag.Value.String()
		if name == "config" { // the agent starts pb from another folder
			if value, err = filepath.Abs(value); err != nil {
				return mcpEntry{}, mcpInstallRefusal("The --config path cannot be made absolute (%v). Give the full path.", err)
			}
		}
		entry.Args = append(entry.Args, "--"+name+"="+value)
	}
	entry.Args = append(entry.Args, "mcp")
	if options.filter.ReadOnly {
		entry.Args = append(entry.Args, "--read-only")
	}
	if len(options.filter.Toolsets) > 0 {
		entry.Args = append(entry.Args, "--toolsets="+strings.Join(options.filter.Toolsets, ","))
	}
	if len(options.filter.Tools) > 0 {
		entry.Args = append(entry.Args, "--tools="+strings.Join(options.filter.Tools, ","))
	}
	if options.search {
		entry.Args = append(entry.Args, "--tool-search")
	}
	return entry, nil
}

func mcpHostedEntry(cfg *config.Config, options mcpOptions) (mcpEntry, error) {
	if cfg == nil || cfg.ServerURL == "" {
		return mcpEntry{}, commandRejection{reason: commandRejectMissingServer}
	}
	address := strings.TrimRight(cfg.ServerURL, "/") + "/v1/mcp"
	var query []string
	if options.filter.ReadOnly {
		query = append(query, "readonly=1")
	}
	for name, values := range map[string][]string{"toolsets": options.filter.Toolsets, "tools": options.filter.Tools} {
		if len(values) > 0 {
			escaped := make([]string, len(values))
			for i := range values {
				escaped[i] = url.QueryEscape(values[i])
			}
			query = append(query, name+"="+strings.Join(escaped, ","))
		}
	}
	if options.search {
		query = append(query, "tool_search=1")
	}
	slices.Sort(query)
	if len(query) > 0 {
		address += "?" + strings.Join(query, "&")
	}
	return mcpEntry{URL: address}, nil
}

// mcpProgram is the path the agent starts pb by: the one on PATH when it is this same program, because an update can
// move the file a link points to.
func mcpProgram() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	found, err := exec.LookPath("pb")
	if err != nil {
		return self, nil
	}
	if found, err = filepath.Abs(found); err != nil {
		return self, nil
	}
	a, errA := os.Stat(self)
	b, errB := os.Stat(found)
	if errA == nil && errB == nil && os.SameFile(a, b) {
		return found, nil
	}
	return self, nil
}

type mcpInstallResult struct {
	Agent  string `json:"agent"`
	Action string `json:"action"` // added, updated, unchanged, removed or absent
	Path   string `json:"path"`
	DryRun bool   `json:"dry_run,omitempty"`
	Entry  string `json:"entry,omitempty"`
	next   string
	title  string
}

var mcpEntryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// changeMCPAgents adds (want) or removes (nil) the entry in each agent. Every change is worked out before the first file
// is written, so a file pb must not touch stops the command before it changed another.
func changeMCPAgents(command *cobra.Command, ids []string, name string, want *mcpEntry, dryRun bool) error {
	if !mcpEntryName.MatchString(name) {
		return usageError{err: errors.New("invalid --name"), publicMessage: "--name must be 1 to 64 letters, digits, - or _, starting with a letter or digit."}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return mcpInstallRefusal("pb could not find your home folder (%v).", err)
	}
	//paperboat:allow-source-policy raw-user-path owner=mcp-install reason=other-agents-settings-files
	settings, err := os.UserConfigDir()
	if err != nil {
		return mcpInstallRefusal("pb could not find your settings folder (%v).", err)
	}
	type change struct {
		result    mcpInstallResult
		old, next []byte
	}
	var changes []change
	agents := mcpAgents()
	for _, id := range slices.Compact(slices.Sorted(slices.Values(ids))) {
		i := slices.IndexFunc(agents, func(a mcpAgent) bool { return a.id == id })
		if i < 0 {
			return usageError{err: fmt.Errorf("unknown agent %q", id), publicMessage: fmt.Sprintf("pb does not know the agent %q. It can set up: %s.", id, mcpAgentIDs())}
		}
		agent := agents[i]
		path := agent.path(home, settings)
		old, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return mcpInstallRefusal("Could not read %s (%v). Nothing was changed.", path, err)
		}
		var entry map[string]any
		if want != nil {
			if entry = agent.entry(*want); entry == nil {
				return mcpInstallRefusal("%s cannot connect to a hosted server from its settings file. Leave --hosted out.", agent.title)
			}
		}
		next, action, shown, err := agent.edit(old, name, entry)
		if err != nil {
			return mcpInstallRefusal("pb left %s alone: %v. Nothing was changed.", path, err)
		}
		changes = append(changes, change{mcpInstallResult{Agent: id, Action: action, Path: path, DryRun: dryRun, Entry: shown, next: agent.next, title: agent.title}, old, next})
	}
	var results []mcpInstallResult
	for _, c := range changes {
		if !dryRun && c.result.Action != "unchanged" && c.result.Action != "absent" {
			if err := mcpReplaceFile(c.result.Path, c.old, c.next); err != nil {
				return mcpInstallRefusal("Could not change %s (%v). The file is as it was.", c.result.Path, err)
			}
		}
		results = append(results, c.result)
	}
	if wantsJSON(command) {
		return writeCLIJSON(command.OutOrStdout(), results)
	}
	return printMCPInstall(command.OutOrStdout(), results)
}

func printMCPInstall(out io.Writer, results []mcpInstallResult) error {
	var text strings.Builder
	for _, r := range results {
		would := ""
		if r.DryRun {
			would = "Would be "
		}
		switch r.Action {
		case "unchanged":
			fmt.Fprintf(&text, "%s: Paperboat is already set up in %s.\n", r.title, r.Path)
		case "absent":
			fmt.Fprintf(&text, "%s: Paperboat is not in %s. Nothing to remove.\n", r.title, r.Path)
		case "removed":
			fmt.Fprintf(&text, "%s: %sremoved from %s.\n", r.title, would, r.Path)
		default:
			fmt.Fprintf(&text, "%s: %s%s in %s:\n%s", r.title, would, r.Action, r.Path, indentMCP(r.Entry))
			if !r.DryRun {
				fmt.Fprintf(&text, "%s\n", r.next)
			}
		}
	}
	if len(results) > 0 && results[0].DryRun {
		text.WriteString("Nothing was written.\n")
	}
	_, err := io.WriteString(out, text.String())
	return err
}

func indentMCP(text string) string {
	return "  " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n  ") + "\n"
}

// mcpReplaceFile writes the new content next to the file and renames it over, keeping the file's mode and the file a
// link points to. A file that changed since it was read is left alone: agents rewrite their settings while they run.
func mcpReplaceFile(path string, old, next []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := os.FileMode(0o600) // these files can hold tokens
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=mcp-install reason=synced-temp-same-directory-unchanged-check
	temp, err := os.CreateTemp(filepath.Dir(path), ".pb-mcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(next)
	if err == nil && runtime.GOOS != "windows" {
		err = temp.Chmod(mode)
	}
	if err == nil {
		err = temp.Sync()
	}
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}
	now, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if string(now) != string(old) {
		return errors.New("another program changed it just now; try again")
	}
	for attempt := 0; ; attempt++ {
		//paperboat:allow-source-policy atomic-replacement owner=mcp-install reason=synced-temp-same-directory-unchanged-check
		if err = os.Rename(temp.Name(), path); err == nil || attempt == 5 || runtime.GOOS != "windows" {
			return err
		}
		//paperboat:allow-source-policy sleep owner=mcp-install reason=bounded-windows-sharing-retry
		time.Sleep(100 * time.Millisecond) // Windows refuses while another program reads the file
	}
}

// mcpIsPaperboat reports whether an existing entry of the wanted name is one pb wrote: only such an entry is replaced
// or removed.
func mcpIsPaperboat(entry any) bool {
	raw, err := json.Marshal(entry)
	if err != nil {
		return false
	}
	var fields struct {
		Command any      `json:"command"`
		Args    []string `json:"args"`
		URL     string   `json:"url"`
		HTTPURL string   `json:"httpUrl"`
		Server  string   `json:"serverUrl"`
	}
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	words := fields.Args
	switch command := fields.Command.(type) {
	case string:
		words = append([]string{command}, words...)
	case []any:
		for _, word := range command {
			words = append(words, fmt.Sprint(word))
		}
	}
	if len(words) > 1 {
		program := strings.ToLower(filepath.Base(strings.ReplaceAll(words[0], `\`, "/")))
		return strings.HasPrefix(program, "pb") && slices.Contains(words[1:], "mcp")
	}
	for _, address := range []string{fields.URL, fields.HTTPURL, fields.Server} {
		if path, _, _ := strings.Cut(address, "?"); strings.HasSuffix(path, "/v1/mcp") {
			return true
		}
	}
	return false
}

var errMCPForeign = errors.New("it already has another server with this name; choose one with --name, or remove that one first")
