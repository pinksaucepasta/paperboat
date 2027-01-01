//go:build linux

package appcore

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A send lives in this process only, which the foreground service keeps alive (Transfers.kt). When it ends all the same
// (force stop, a restart of the phone), a small file per send is left, and the next start says what did not finish.

func (c *Core) unfinishedDir() string { return filepath.Join(slotDir(c.dataDir, c.slot), "unfinished") }

// markUnfinished leaves t's file, which closeFiles removes at every end of t. Without it only that message is missing.
func (c *Core) markUnfinished(t *transfer) {
	what := "Sending "
	if t.share != nil {
		what = "Sharing "
	}
	marker := filepath.Join(c.unfinishedDir(), t.id)
	if os.MkdirAll(c.unfinishedDir(), 0o700) == nil && os.WriteFile(marker, []byte(what+t.name), 0o600) == nil {
		t.marker = marker
	}
}

// takeUnfinished says once what an earlier process did not finish, or "".
func (c *Core) takeUnfinished() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, _ := os.ReadDir(c.unfinishedDir())
	var left []string
	for _, entry := range entries {
		if c.transfers[entry.Name()] != nil {
			continue
		}
		marker := filepath.Join(c.unfinishedDir(), entry.Name())
		what, err := os.ReadFile(marker)
		if os.Remove(marker) == nil && err == nil && len(what) > 0 && !slices.Contains(left, string(what)) {
			left = append(left, string(what))
		}
	}
	if len(left) == 0 {
		return ""
	}
	return strings.Join(left, " and ") + " did not finish because Paperboat was stopped. Choose the files again."
}

// tellFailed repeats the sends that wait for Retry to an app whose screen was closed meanwhile.
func (c *Core) tellFailed() {
	c.mu.Lock()
	var waiting []*transfer
	for _, t := range c.transfers {
		if !t.incoming {
			waiting = append(waiting, t)
		}
	}
	c.mu.Unlock()
	for _, t := range waiting {
		t.mu.Lock()
		message, idle := t.failed, t.cancel == nil
		t.mu.Unlock()
		if idle && message != "" {
			c.transferEvent(t, "failed", t.committed(), message)
		}
	}
}
