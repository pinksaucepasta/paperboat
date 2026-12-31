package hostinstall

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/agentskill"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// removeAgentSkill takes pb's skill for AI agents out of the account's home and its own Claude Code folder.
func removeAgentSkill(home string) error {
	claude := ""
	if cfg, err := config.Load(""); err == nil { // an unreadable config must not keep the rest from going
		claude = cfg.ClaudeConfigDir
	}
	_, _, err := agentskill.Sync(home, claude, false)
	return err
}
