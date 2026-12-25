package main

import (
	"bytes"
	stdjson "encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func mcpAgentByID(t *testing.T, id string) mcpAgent {
	t.Helper()
	for _, agent := range mcpAgents() {
		if agent.id == id {
			return agent
		}
	}
	t.Fatalf("no agent %s", id)
	return mcpAgent{}
}

var mcpTestEntry = mcpEntry{Command: `C:\Program Files\pb.exe`, Args: []string{"--config=/a b.json", "mcp", "--read-only"}}

// For every agent: install, install again, change, uninstall. The person's own settings, comments and layout stay byte
// for byte, and uninstall gives the original back in meaning.
func TestMCPInstallKeepsEverythingElse(t *testing.T) {
	json := "// my settings\n{\n  \"theme\": \"dark\", // keep\n  \"KEYS\": {\n    \"other\": { \"command\": \"x\", \"args\": [] }, // mine\n  }CLOSE,\n}\n"
	toml := "# my settings\nmodel = \"m\"\n\n[mcp_servers.other]\ncommand = \"x\" # mine\n\n[profiles.a]\nk = 2026-01-02\n"
	yaml := "# my settings\nmodel: m\nextensions:\n  # tools\n  other: # mine\n    cmd: x\n    timeout: 300\n\nzone: 1\n"
	for _, agent := range mcpAgents() {
		t.Run(agent.id, func(t *testing.T) {
			keys := strings.NewReplacer("KEYS", strings.Join(agent.keys, `": {"`), "CLOSE", strings.Repeat("}", max(0, len(agent.keys)-1)))
			files := map[string]string{"empty": "", "with settings": keys.Replace(json), "no servers": `{"a":1}`,
				"strict": keys.Replace("{\n  \"KEYS\": {\n    \"other\": {\"command\": \"x\"}\n  }CLOSE\n}\n")}
			switch agent.format {
			case mcpTOML:
				files = map[string]string{"empty": "", "with settings": toml, "no servers": "model = \"m\"\n"}
			case mcpYAML:
				files = map[string]string{"empty": "", "with settings": yaml, "no servers": "model: m", "none yet": "extensions: {} # mine\nmodel: m\n",
					"flush": "extensions:\n    other:\n        cmd: x"}
			}
			for name, before := range files {
				first, action, shown, err := agent.edit([]byte(before), "paperboat", agent.entry(mcpTestEntry))
				if err != nil || action != "added" || shown == "" {
					t.Fatalf("%s: %s %v", name, action, err)
				}
				for _, line := range strings.Split(strings.TrimSpace(before), "\n") {
					if name == "with settings" && !strings.Contains(string(first), line) {
						t.Errorf("%s: lost the line %q:\n%s", name, line, first)
					}
				}
				if again, action, _, err := agent.edit(first, "paperboat", agent.entry(mcpTestEntry)); err != nil || action != "unchanged" || !bytes.Equal(again, first) {
					t.Errorf("%s: a second install: %s %v", name, action, err)
				}
				if _, action, _, err := agent.edit(first, "paperboat", agent.entry(mcpEntry{Command: "/usr/bin/pb", Args: []string{"mcp"}})); err != nil || action != "updated" {
					t.Errorf("%s: a changed install: %s %v", name, action, err)
				}
				gone, action, _, err := agent.edit(first, "paperboat", nil)
				if err != nil || action != "removed" || strings.Contains(string(gone), "paperboat") {
					t.Fatalf("%s: uninstall: %s %v\n%s", name, action, err, gone)
				}
				if name == "with settings" && !strings.Contains(string(gone), "mine") {
					t.Errorf("%s: uninstall lost a comment:\n%s", name, gone)
				}
				if name != "with settings" && agent.format == mcpJSON { // strict JSON in, strict JSON out
					for _, out := range [][]byte{first, gone} {
						if !stdjson.Valid(out) {
							t.Errorf("%s: not strict JSON:\n%s", name, out)
						}
					}
				}
				if _, action, _, err := agent.edit(gone, "paperboat", nil); err != nil || action != "absent" {
					t.Errorf("%s: a second uninstall: %s %v", name, action, err)
				}
			}
			if hosted := agent.entry(mcpEntry{URL: "https://api.example.test/v1/mcp?readonly=1"}); hosted != nil {
				if !mcpIsPaperboat(hosted) {
					t.Error("a hosted entry is not known as ours, so uninstall would refuse it")
				}
			} else if !slices.Contains([]string{"claude-desktop", "auggie", "lm-studio"}, agent.id) {
				t.Error("no hosted entry")
			}
		})
	}
}

// A file pb does not understand, and another server that has the name, are left alone.
func TestMCPInstallRefuses(t *testing.T) {
	cursor, codex, goose := mcpAgentByID(t, "cursor"), mcpAgentByID(t, "codex"), mcpAgentByID(t, "goose")
	for name, c := range map[string]struct {
		agent mcpAgent
		file  string
	}{
		"broken JSON":            {cursor, `{"mcpServers": {`},
		"not an object":          {cursor, `[]`},
		"servers is a list":      {cursor, `{"mcpServers": []}`},
		"another server":         {cursor, `{"mcpServers": {"paperboat": {"command": "node", "args": ["mcp"]}}}`},
		"broken TOML":            {codex, "[mcp_servers"},
		"another server in TOML": {codex, "[mcp_servers.paperboat]\ncommand = \"node\"\n"},
		"inline table":           {codex, "mcp_servers = { paperboat = { command = \"pb\", args = [\"mcp\"] } }\n"},
		"header inside a string": {codex, "x = '''\n[mcp_servers.paperboat]\n'''\n\n[mcp_servers.paperboat]\ncommand = \"pb\"\nargs = [\"mcp\"]\n"},
		"broken YAML":            {goose, "extensions: ["},
		"another server in YAML": {goose, "extensions:\n  paperboat:\n    cmd: node\n"},
		"inline YAML":            {goose, "extensions: {other: {cmd: x}}\n"},
		"quoted name in YAML":    {goose, "extensions:\n  \"paperboat\":\n    cmd: pb\n    args: [mcp]\n"},
		"two YAML documents":     {goose, "a: 1\n---\nextensions:\n  other: {}\n"},
	} {
		if _, action, _, err := c.agent.edit([]byte(c.file), "paperboat", c.agent.entry(mcpTestEntry)); err == nil {
			t.Errorf("%s: %s", name, action)
		}
	}
}

// Where each agent keeps its servers, on the system the test runs on, and the variables that move the file.
func TestMCPInstallPaths(t *testing.T) {
	overrides := map[string]string{"claude-code": "CLAUDE_CONFIG_DIR", "codex": "CODEX_HOME", "vscode": "COPILOT_HOME", "copilot-cli": "COPILOT_HOME",
		"gemini-cli": "GEMINI_CLI_HOME", "cline": "CLINE_MCP_SETTINGS_PATH", "goose": "GOOSE_PATH_ROOT", "grok": "GROK_HOME", "qwen-code": "QWEN_HOME", "kimi-code": "KIMI_CODE_HOME"}
	for _, variable := range overrides {
		t.Setenv(variable, "")
	}
	home, config := filepath.Join("h", "me"), filepath.Join("c", "fg")
	want := map[string]string{
		"claude-code": "h/me/.claude.json", "claude-desktop": "c/fg/Claude/claude_desktop_config.json", "codex": "h/me/.codex/config.toml",
		"cursor": "h/me/.cursor/mcp.json", "vscode": "h/me/.copilot/mcp-config.json", "copilot-cli": "h/me/.copilot/mcp-config.json",
		"antigravity": "h/me/.gemini/config/mcp_config.json", "gemini-cli": "h/me/.gemini/settings.json", "devin-desktop": "h/me/.config/devin/mcp_config.json",
		"zed": "h/me/.config/zed/settings.json", "opencode": "h/me/.config/opencode/opencode.json", "kilo": "h/me/.config/kilo/kilo.json",
		"cline": "h/me/.cline/data/settings/cline_mcp_settings.json", "kiro": "h/me/.kiro/settings/mcp.json", "junie": "h/me/.junie/mcp/mcp.json",
		"goose": "h/me/.config/goose/config.yaml", "amp": "h/me/.config/amp/settings.json", "warp": "h/me/.warp/.mcp.json", "droid": "h/me/.factory/mcp.json",
		"grok": "h/me/.grok/config.toml", "qwen-code": "h/me/.qwen/settings.json", "kimi-code": "h/me/.kimi-code/mcp.json", "auggie": "h/me/.augment/settings.json",
		"lm-studio": "h/me/.lmstudio/mcp.json", "visual-studio": "",
	}
	if runtime.GOOS == "windows" {
		want["devin-desktop"], want["zed"] = "c/fg/devin/mcp_config.json", "c/fg/Zed/settings.json"
		want["goose"], want["visual-studio"] = "c/fg/Block/goose/config/config.yaml", "h/me/.mcp.json"
	}
	for _, agent := range mcpAgents() {
		if got := filepath.ToSlash(agent.path(home, config)); got != want[agent.id] {
			t.Errorf("%s: %q, want %q", agent.id, got, want[agent.id])
		}
		if variable := overrides[agent.id]; variable != "" {
			t.Setenv(variable, "moved")
			if got := filepath.ToSlash(agent.path(home, config)); !strings.HasPrefix(got, "moved") {
				t.Errorf("%s ignores %s: %q", agent.id, variable, got)
			}
			t.Setenv(variable, "")
		}
	}
}

// The command itself, on real files: several agents at once, dry run, and nothing written when one file is refused.
func TestMCPInstallCommand(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, home)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	t.Setenv("GEMINI_CLI_HOME", "")
	run := func(args ...string) (string, error) {
		root := newRootCommand()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"mcp"}, args...))
		err := root.Execute()
		return out.String(), err
	}
	cursor := filepath.Join(home, ".cursor", "mcp.json")
	if out, err := run("install", "cursor", "--dry-run"); err != nil || !strings.Contains(out, "Nothing was written") || fileExists(cursor) {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("install", "cursor", "gemini-cli"); err == nil || fileExists(cursor) {
		t.Fatalf("one refused file must stop all: %v\n%s", err, out)
	}
	if out, err := run("install", "cursor", "codex", "--read-only", "--toolsets", "machines,tunnels"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(cursor); err != nil || !strings.Contains(string(data), "--toolsets=machines,tunnels") || !strings.Contains(string(data), "--read-only") {
		t.Fatalf("%s %v", data, err)
	}
	for _, args := range [][]string{{"install", "cursor", "--toolsets", "machinez"}, {"install", "emacs"}, {"install"}, {"install", "cursor", "--name", "a b"}} {
		if out, err := run(args...); err == nil {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
	if out, err := run("uninstall", "cursor", "codex"); err != nil || strings.Count(out, "removed from") != 2 {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	// VS Code and Copilot CLI read one file: it is written once and emptied once.
	if out, err := run("install", "vscode", "copilot-cli"); err != nil || strings.Count(out, "already set up") != 1 {
		t.Fatalf("shared file: %v\n%s", err, out)
	}
	if out, err := run("uninstall", "vscode", "copilot-cli"); err != nil || strings.Count(out, "removed from") != 1 {
		t.Fatalf("shared file, uninstall: %v\n%s", err, out)
	}
}
