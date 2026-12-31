package hostinstall

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/agentskill"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// removeAgentSkill takes pb's skill for AI agents out of the account's home and its own Claude Code folders.
func removeAgentSkill(home string) error {
	var claude []string
	if cfg, err := config.Load(""); err == nil { // an unreadable config must not keep the rest from going
		claude = cfg.ClaudeConfigDirs
	}
	_, _, err := agentskill.Sync(home, claude, false)
	return err
}
