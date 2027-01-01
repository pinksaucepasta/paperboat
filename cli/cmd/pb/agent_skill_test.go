package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/agentskill"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// Every pb command the skill shows exists, with these flags, values and arguments.
func TestAgentSkillCommandsExist(t *testing.T) {
	checked := 0
	for file, content := range agentskill.Files() {
		for _, line := range skillCommands(content) {
			checked++
			if problem := skillCommandProblem(line); problem != "" {
				t.Errorf("%s: %s: %s", file, line, problem)
			}
		}
	}
	if checked < 40 {
		t.Fatalf("found only %d commands", checked)
	}
	for _, wrong := range []string{"pb machines", "pb tunnel lst --help", "pb exec homelab --cwdd /x -- ls", "pb tunnel <port> 3000 --ttl soon", "pb tunnel lst", "pb send a --too b", "pb ls extra"} {
		if skillCommandProblem(wrong) == "" {
			t.Errorf("%q passed", wrong)
		}
	}
}

// skillCommands are the pb commands in a file's code: whole lines of code blocks, and inline code.
func skillCommands(content string) []string {
	var found []string
	inline := regexp.MustCompile("`(pb [^`]+)`")
	code := false
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			code = !code
		case code && strings.HasPrefix(trimmed, "pb "):
			found = append(found, trimmed)
		case !code:
			for _, match := range inline.FindAllStringSubmatch(line, -1) {
				if !strings.Contains(match[1], "<command>") && match[1] != "pb command" {
					found = append(found, match[1])
				}
			}
		}
	}
	return found
}

func skillCommandProblem(line string) string {
	args := strings.Fields(line)[1:]
	root := newRootCommand()
	command, rest, err := root.Find(args)
	if err != nil {
		return err.Error()
	}
	if command == root {
		return "no such command"
	}
	if command.DisableFlagParsing { // pb scp and rsync hand everything on
		return ""
	}
	rest = slices.DeleteFunc(rest, func(arg string) bool { return arg == "--help" }) // every command has it
	if err := command.ParseFlags(rest); err != nil {
		return err.Error()
	}
	given := command.Flags().Args()
	// Prose names a command alone (`pb exec`); a command with arguments or flags must be complete.
	if len(rest) == 0 {
		return ""
	}
	if command.HasAvailableSubCommands() && !command.Runnable() && len(given) > 0 {
		return "no such subcommand"
	}
	if err := command.ValidateArgs(given); err != nil {
		return err.Error()
	}
	return ""
}

// `pb mcp install` and the skill know the same agents.
func TestAgentsAreOneList(t *testing.T) {
	var ours, skill []string
	for _, agent := range mcpAgents() {
		ours = append(ours, agent.id)
	}
	for _, agent := range agentskill.Agents {
		skill = append(skill, agent.ID)
	}
	if !slices.Equal(ours, skill) {
		t.Fatalf("mcp install has %v, the skill %v", ours, skill)
	}
}

// A container's pb without an install record has nobody else who takes the skill away.
func TestUninstallRemovesTheAgentSkill(t *testing.T) {
	uninstallIsolatePurgeHome(t)
	home := t.TempDir()
	previous := agentSkillHome
	agentSkillHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { agentSkillHome = previous })
	for name, clean := range map[string]func(){
		"the user's own uninstall": func() { _ = purgeUserPaperboatState(accountTestCommand(t), nil) },
		"the login user's step":    func() { cleanOwnAccount(accountTestCommand(t)) },
	} {
		if _, _, err := agentskill.Sync(home, nil, true); err != nil {
			t.Fatal(err)
		}
		clean()
		if _, err := os.Stat(filepath.Join(home, ".agents", "skills", agentskill.Name)); !os.IsNotExist(err) {
			t.Errorf("%s left the skill: %v", name, err)
		}
	}
}

func TestConfigSetAgentSkill(t *testing.T) {
	home := t.TempDir()
	previous := agentSkillHome
	agentSkillHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { agentSkillHome = previous })
	path := filepath.Join(t.TempDir(), "config.json")
	skill := filepath.Join(home, ".agents", "skills", agentskill.Name, "SKILL.md")
	set := func(value string) error {
		root := newRootCommand()
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"--config", path, "config", "set", "agent-skill", value})
		return root.ExecuteContext(t.Context())
	}
	for _, step := range []struct {
		value, saved string
		present      bool
	}{{"on", "", true}, {"off", "off", false}, {"on", "", true}} {
		if err := set(step.value); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil || cfg.AgentSkill != step.saved {
			t.Fatalf("%s: saved %q, %v", step.value, cfg.AgentSkill, err)
		}
		if _, err := os.Stat(skill); (err == nil) != step.present {
			t.Fatalf("%s: skill file: %v", step.value, err)
		}
	}
	// A shell with CLAUDE_CONFIG_DIR tells the service, which has no such variable, where Claude Code's skills are.
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	if err := set("on"); err != nil {
		t.Fatal(err)
	}
	if cfg, err := config.Load(path); err != nil || !slices.Equal(cfg.ClaudeConfigDirs, []string{claude}) {
		t.Fatalf("saved Claude folder %q, %v", cfg.ClaudeConfigDirs, err)
	}
	if _, err := os.Stat(filepath.Join(claude, "skills", agentskill.Name, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	// A second Claude account has its own folder: both have the skill while it is on, neither when it is off.
	second := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", second)
	both := func(value string, present bool) {
		t.Helper()
		if err := set(value); err != nil {
			t.Fatal(err)
		}
		for _, folder := range []string{claude, second} {
			if _, err := os.Stat(filepath.Join(folder, "skills", agentskill.Name, "SKILL.md")); (err == nil) != present {
				t.Fatalf("%s: %s: %v", value, folder, err)
			}
		}
	}
	both("on", true)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	both("off", false)
	both("on", true)
	// The list is short: the folder that leaves it is cleared.
	for range maxClaudeFolders - 1 {
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		if err := set("on"); err != nil {
			t.Fatal(err)
		}
	}
	if cfg, err := config.Load(path); err != nil || len(cfg.ClaudeConfigDirs) != maxClaudeFolders || cfg.ClaudeConfigDirs[0] != second {
		t.Fatalf("saved Claude folders %q, %v", cfg.ClaudeConfigDirs, err)
	}
	if _, err := os.Stat(filepath.Join(claude, "skills")); !os.IsNotExist(err) {
		t.Fatalf("the skill stayed in a folder pb has forgotten: %v", err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := set("maybe"); err == nil {
		t.Fatal("maybe was accepted")
	}

	// Off stays off at the next sign-in; on says once that it is new.
	var out bytes.Buffer
	noteAgentSkill(&config.Config{AgentSkill: "off"}, &out)
	if _, err := os.Stat(skill); err == nil || out.Len() != 0 {
		t.Fatalf("off: %v, %q", err, out.String())
	}
	noteAgentSkill(&config.Config{}, &out)
	noteAgentSkill(&config.Config{}, &out)
	if out.String() != agentSkillNotice+"\n" {
		t.Fatalf("on: %q", out.String())
	}
}
