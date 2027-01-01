//go:build linux

package appcore

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// tellTerminals gives the app the terminals that need its person or finished long work, whenever they change: the server
// says which, their machines say the words, end-to-end encrypted. A machine that does not answer leaves them out.
func (c *Core) tellTerminals(ctx context.Context, s *session, client *api.Client, terminals []api.AppTerminal) {
	if device := c.device.Load(); device != nil && device.TerminalNotices != nil && !*device.TerminalNotices {
		terminals = nil // switched off here, though the server may not have heard yet
	}
	var key strings.Builder
	key.WriteString(s.profile.MachineID)
	ids := map[string][]string{} // by workspace: a terminal's details are read in its own
	for _, t := range terminals {
		fmt.Fprintf(&key, "\n%s %d", t.ID, t.Since.UnixNano())
		ids[t.Workspace] = append(ids[t.Workspace], t.ID)
	}
	now := key.String()
	if before := c.told.Swap(&now); before != nil && *before == now {
		return
	}
	var grants []terminaldetails.Grant
	for workspace, ids := range ids {
		if in, err := client.ForWorkspace(workspace); err == nil {
			some, _ := in.TerminalDetailGrants(ctx, ids)
			grants = append(grants, some...)
		}
	}
	var details map[string]terminaldetails.Session
	if len(grants) > 0 {
		details = tunnel.ReadTerminalDetails(ctx, s.tunnel, grants)
	}
	rows := make([]map[string]any, 0, len(terminals))
	for _, t := range terminals {
		row := map[string]any{"id": t.ID, "since": t.Since.UnixMilli(), "machineId": t.MachineID, "machine": t.MachineName, "name": t.Name, "state": t.State, "workspace": t.Workspace}
		if status := details[t.ID].Status; status != nil {
			row["program"], row["message"] = programName(status.App), status.Message
			if t.State == terminaldetails.StatusDone && status.State == terminaldetails.StatusFailed {
				row["state"] = status.State
			}
		}
		rows = append(rows, row)
	}
	c.emit("terminal.attention", map[string]any{"terminals": rows})
}

// programName is a program's identifier as a name: "claude-code" is Claude.
func programName(app string) string {
	name, _, _ := strings.Cut(app, "-")
	first, size := utf8.DecodeRuneInString(name)
	if size == 0 {
		return ""
	}
	return string(unicode.ToUpper(first)) + name[size:]
}

// terminalNotices is terminal.notices {on}: the person's choice on this phone, which the server follows.
func (c *Core) terminalNotices(a arguments) (any, error) {
	on, ok := a["on"].(bool)
	device := c.device.Load()
	if !ok || device == nil {
		return nil, failure("invalid_request", "That setting is not allowed. Update the app.", nil)
	}
	reported := *device
	reported.TerminalNotices = &on
	c.device.Store(&reported)
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	if s != nil { // else signing in reports it
		go c.untilDone(func(ctx context.Context) error {
			c.mu.Lock()
			over := c.session != s
			c.mu.Unlock()
			if over || c.device.Load() != &reported { // signed out, or a newer choice
				return nil
			}
			return c.reportDevice(ctx, s, reported)
		})
	}
	return nil, nil
}
