package main

import (
	"bytes"
	stdjson "encoding/json"
	"os"
	"path/filepath"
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
	for _, agent := range mcpAgents() {
		t.Run(agent.id, func(t *testing.T) {
			keys := strings.NewReplacer("KEYS", strings.Join(agent.keys, `": {"`), "CLOSE", strings.Repeat("}", max(0, len(agent.keys)-1)))
			old := keys.Replace(json)
			if agent.toml {
				old = toml
			}
			for name, before := range map[string]string{"with settings": old, "empty": "", "no servers": map[bool]string{true: "model = \"m\"\n", false: "{\"a\":1}"}[agent.toml],
				"strict": map[bool]string{true: toml, false: keys.Replace("{\n  \"KEYS\": {\n    \"other\": {\"command\": \"x\"}\n  }CLOSE\n}\n")}[agent.toml]} {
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
				if name != "with settings" && !agent.toml { // strict JSON in, strict JSON out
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
			} else if agent.id != "claude-desktop" {
				t.Error("no hosted entry")
			}
		})
	}
}

// A file pb does not understand, and another server that has the name, are left alone.
func TestMCPInstallRefuses(t *testing.T) {
	cursor, codex := mcpAgentByID(t, "cursor"), mcpAgentByID(t, "codex")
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
	} {
		if _, action, _, err := c.agent.edit([]byte(c.file), "paperboat", c.agent.entry(mcpTestEntry)); err == nil {
			t.Errorf("%s: %s", name, action)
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
}
