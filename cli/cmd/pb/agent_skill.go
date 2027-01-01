package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/agentskill"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/spf13/cobra"
)

const agentSkillNotice = "Added a skill that teaches AI agents on this computer to use pb. Turn it off with `pb config set agent-skill off`."

// agentSkillHome is this account's home; the test binary has none, so a sign-in test never writes into a real one.
var agentSkillHome = os.UserHomeDir

// maxClaudeFolders bounds the Claude Code folders kept in mind; most people have one, some one for each account.
const maxClaudeFolders = 16

// syncAgentSkill brings the skill in this account's home in line with the setting, and tells the service of this shell's
// CLAUDE_CONFIG_DIR.
func syncAgentSkill(cfg *config.Config) (folders []string, changed bool, err error) {
	home, err := agentSkillHome()
	if err != nil {
		return nil, false, err
	}
	if claude := os.Getenv("CLAUDE_CONFIG_DIR"); filepath.IsAbs(claude) && !slices.Contains(cfg.ClaudeConfigDirs, claude) {
		cfg.ClaudeConfigDirs = append(cfg.ClaudeConfigDirs, claude)
		if len(cfg.ClaudeConfigDirs) > maxClaudeFolders { // cleared before it is forgotten: nothing else knows of it
			if err := agentskill.Leave(cfg.ClaudeConfigDirs[0]); err != nil {
				return nil, false, err
			}
			cfg.ClaudeConfigDirs = cfg.ClaudeConfigDirs[1:]
		}
		if err := cfg.Save(); err != nil {
			return nil, false, err
		}
	}
	return agentskill.Sync(home, cfg.ClaudeConfigDirs, cfg.AgentSkill != "off")
}

// removeAgentSkill takes the skill out of this account's home and its Claude Code folders.
func removeAgentSkill(command *cobra.Command) error {
	home, err := agentSkillHome()
	if err != nil {
		return nil // without a home there is none
	}
	var claude []string
	if cfg, err := config.Load(configPathFlag(command)); err == nil { // an unreadable one must not keep the rest
		claude = cfg.ClaudeConfigDirs
	}
	_, _, err = agentskill.Sync(home, claude, false)
	return err
}

// noteAgentSkill writes the skill after a sign-in and says so when it is new here. It never fails the sign-in: the
// service tries again at its next start.
func noteAgentSkill(cfg *config.Config, output io.Writer) {
	if folders, changed, err := syncAgentSkill(cfg); err == nil && changed && len(folders) > 0 {
		fmt.Fprintln(output, agentSkillNotice)
	}
}

// installedAgentSkill has the installed pb write the skill as the login user (pb install may run as root, which never
// writes into a home) and returns its folders. None when it is off, or when that user cannot be told yet (a container
// before its first start); the service then writes it.
func installedAgentSkill(ctx context.Context, executable string) []string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := hostinstall.LoginUserOutput(ctx, executable, "daemon", "__userdir", "agent-skill")
	if err != nil {
		return nil
	}
	lines := strings.FieldsFunc(string(output), func(r rune) bool { return r == '\n' || r == '\r' })
	return slices.DeleteFunc(lines, func(line string) bool { return !filepath.IsAbs(line) }) // a warning is not a folder
}
