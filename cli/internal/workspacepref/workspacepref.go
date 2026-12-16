// Package workspacepref is where `pb switch` keeps the active workspace, read by the CLI and by the daemon, which
// names local machines after it.
package workspacepref

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// Version is the preference records' format.
const Version = 1

// File is the active workspace record.
type File struct {
	Version   int    `json:"version"`
	Workspace string `json:"workspace"`
}

// Path is the record of one preference scope ("active", "machine:<workspace>") for a server and account.
func Path(cfg *config.Config, server, accountID, scope string) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.Path()) == "" || strings.TrimSpace(server) == "" || strings.TrimSpace(accountID) == "" {
		return "", errors.New("workspace preferences require a config path, server, and account ID")
	}
	configPath, err := filepath.Abs(cfg.Path())
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(strings.TrimSpace(server) + "\x00" + strings.TrimSpace(accountID) + "\x00" + scope))
	return configPath + ".workspaces/" + hex.EncodeToString(key[:]) + ".json", nil
}

// LoadActive is the workspace `pb switch` saved, or "" when none was.
func LoadActive(cfg *config.Config, server, accountID string) (string, error) {
	path, err := Path(cfg, server, accountID, "active")
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var stored File
	if err := json.Unmarshal(data, &stored); err != nil {
		return "", fmt.Errorf("parse workspace preference: %w", err)
	}
	if stored.Version != Version || stored.Workspace == "" {
		return "", errors.New("unsupported or empty workspace preference")
	}
	if err := api.ValidateWorkspaceSelector(stored.Workspace); err != nil {
		return "", fmt.Errorf("invalid saved workspace: %w", err)
	}
	return stored.Workspace, nil
}
