//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// The selected workspace scopes the app as the console's workspace cookie and `pb switch` do (console/lib/workspace.ts,
// cli/cmd/pb/workspace.go): every workspace resource request carries ?workspace=<id>, and the server checks membership
// on each one. Unlike the pb daemon, which merges every team's machines into one name space
// (daemoncmd/shared_machines.go), the device's machine list, VPN names, addresses and browser routes are the selected
// workspace's alone: one alias in two workspaces is the machine of the one selected.
type workspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	Role string `json:"role"`
}

var personalWorkspace = workspace{ID: "personal", Name: "Personal", Kind: "personal", Role: "owner"}

func (w workspace) row() map[string]any {
	return map[string]any{"id": w.ID, "name": w.Name, "kind": w.Kind, "role": w.Role}
}

// selected is the session's workspace and the inventory generation it was selected under.
func (s *session) selected() (workspace, uint64) {
	s.scopeMu.Lock()
	defer s.scopeMu.Unlock()
	if s.workspace.ID == "" {
		return personalWorkspace, s.scope
	}
	return s.workspace, s.scope
}

func (c *Core) workspaceFile() string { return filepath.Join(slotDir(c.dataDir, c.slot), "workspace") }

// companySignInCode answers what only waits for the team's company sign-in: the app offers it with a button.
const companySignInCode = "company_sign_in"

type workspaceChoice struct {
	Account string `json:"account"`
	workspace
}

// savedWorkspace is the account's last selection; Personal when none, or another account's, was saved.
func (c *Core) savedWorkspace(account string) workspace {
	raw, err := os.ReadFile(c.workspaceFile())
	var saved workspaceChoice
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &saved) != nil || account == "" || saved.Account != account ||
		!clientapi.ValidWorkspaceSelector(saved.ID) || saved.ID == personalWorkspace.ID || saved.Kind != "team" ||
		strings.TrimSpace(saved.Name) == "" {
		return personalWorkspace
	}
	return saved.workspace
}

// saveWorkspace keeps the selection w across restarts (Personal is the default, so it removes the file). It writes
// only while s is the signed-in session and w still its selection (under filesMu, as sign-out's removal): a late save
// never brings back a file that sign-out or a newer switch removed. Failing to save only costs the choice at the next
// start.
func (c *Core) saveWorkspace(s *session, w workspace) {
	c.filesMu.Lock()
	defer c.filesMu.Unlock()
	if selected, _ := s.selected(); !c.signedIn(s) || selected != w {
		return
	}
	if w.ID == personalWorkspace.ID {
		_ = os.Remove(c.workspaceFile())
		return
	}
	if raw, err := json.Marshal(workspaceChoice{Account: s.profile.Account.ID, workspace: w}); err == nil {
		_ = os.WriteFile(c.workspaceFile(), raw, 0o600)
	}
}

// listWorkspaces is the account's workspaces, read unscoped: a workspace left since must not hide the others.
func (c *Core) listWorkspaces(s *session) (clientapi.WorkspacePage, error) {
	client, err := c.unscopedClient(s)
	if err != nil {
		return clientapi.WorkspacePage{}, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	page, err := client.ListWorkspaces(ctx)
	if err != nil {
		return page, apiFailure("Paperboat could not load your workspaces", err)
	}
	return page, nil
}

func (c *Core) workspacesList(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	page, err := c.listWorkspaces(s)
	if err != nil {
		return nil, err
	}
	current, err := c.reconcileWorkspace(s, page)
	if err != nil {
		return nil, err
	}
	if !c.signedIn(s) { // the signed-out account's workspaces must not reach the next one's screen
		return nil, failure("signed_out", "This phone signed out. Sign in again.", nil)
	}
	items := make([]map[string]any, 0, len(page.Items))
	for _, item := range page.Items {
		row := workspace{ID: item.ID, Name: item.Name, Kind: item.Kind, Role: item.Role}.row()
		if item.SSORequired {
			row["ssoRequired"] = true
			row["ssoSignedIn"] = item.SSOSignedIn != nil && *item.SSOSignedIn
		}
		items = append(items, row)
	}
	return map[string]any{"items": items, "current": current.ID}, nil
}

func (c *Core) workspaceSet(a arguments) (any, error) {
	id := a.str("id")
	if !clientapi.ValidWorkspaceSelector(id) {
		return nil, failure("invalid_request", "Choose a workspace from the list.", nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	page, err := c.listWorkspaces(s)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(page.Items, func(w clientapi.Workspace) bool { return w.ID == id })
	if i < 0 {
		return nil, failure("not_found", "This workspace is gone, or you are no longer a member. Choose another one.", nil)
	}
	item := page.Items[i]
	if item.NeedsSignIn() {
		return nil, failure(companySignInCode, item.Name+" needs company sign-in.", nil)
	}
	return c.switchWorkspace(s, workspace{ID: item.ID, Name: item.Name, Kind: item.Kind, Role: item.Role}, "", "")
}

// reconcileWorkspace checks the selection against a fresh workspace list: a workspace still there keeps its current name
// and role; one that is gone (left, removed, deleted) falls back to Personal, said in the workspace event.
func (c *Core) reconcileWorkspace(s *session, page clientapi.WorkspacePage) (workspace, error) {
	current, _ := s.selected()
	for _, item := range page.Items {
		if item.ID != current.ID {
			continue
		}
		fresh := workspace{ID: item.ID, Name: item.Name, Kind: item.Kind, Role: item.Role}
		if fresh != current {
			s.scopeMu.Lock()
			if s.workspace.ID == fresh.ID {
				s.workspace = fresh
			}
			s.scopeMu.Unlock()
			c.saveWorkspace(s, fresh)
		}
		return fresh, nil
	}
	// The switch's own refresh failure is in its workspace event; only a sign-out stops the list.
	_, err := c.switchWorkspace(s, personalWorkspace, current.Name+" is no longer available to you, so Paperboat switched to Personal.", current.ID)
	var u *userError
	if errors.As(err, &u) && u.code == "signed_out" {
		return personalWorkspace, err
	}
	now, _ := s.selected()
	return now, nil
}

// signedIn says whether s is still the signed-in session.
func (c *Core) signedIn(s *session) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session == s
}

// stillCurrent refuses a reply read for s under selection scope once s signed out (another account's Personal has the
// same id, so the UI's workspace check cannot tell) or the workspace changed since.
func (c *Core) stillCurrent(s *session, scope uint64) error {
	if !c.signedIn(s) {
		return failure("signed_out", "This phone signed out. Sign in again.", nil)
	}
	if _, now := s.selected(); now != scope {
		return failure("conflict", "The workspace changed while this list was loading. Refresh it.", nil)
	}
	return nil
}

// checkSavedWorkspace checks a restored selection once the session opens. When the list cannot be read the selection
// stays: the server still checks membership on every request, and workspaces.list checks again.
func (c *Core) checkSavedWorkspace(s *session) {
	if page, err := c.listWorkspaces(s); err == nil {
		_, _ = c.reconcileWorkspace(s, page)
	}
}

// afterSwitchDecided, when set, runs once a switch of the core has drawn its generation; tests use it to land a
// sign-out exactly there. Atomic, so a switch running from another test never races the write.
var afterSwitchDecided atomic.Pointer[func(*Core)]

// switchWorkspace makes w the selection; with from set, only while the selection is still from (a fallback for a
// workspace found gone must not undo a newer workspace.set). From the moment it is set every request is scoped to w, and the machines,
// names, addresses and routes of the old workspace stop answering before anything else happens; then the old
// workspace's terminals, transfers and VPN flows end, and w's machines are read. When that read fails the switch
// stands with an empty list, and the error says so: the old workspace's machines never come back.
//
// Terminals and transfers are closed rather than kept running as pb keeps its running commands: the app has one
// scoped client, so a terminal's reconnect or a transfer's next step would run under the new workspace, where the
// machine may not exist or mean another machine. Each ends with a message naming the workspace to reopen it in.
func (c *Core) switchWorkspace(s *session, w workspace, message, from string) (any, error) {
	c.switching.Lock()
	defer c.switching.Unlock()
	if selected, _ := s.selected(); from != "" && selected.ID != from {
		return map[string]any{"current": selected.row()}, nil
	}
	// The generation is drawn in the same critical section that finds s signed in, as sign-out draws its own when it
	// ends s: the two are strictly ordered, so nothing of a signed-out session ever carries a newer generation.
	c.mu.Lock()
	current := c.session == s
	var scope uint64
	if current {
		scope = c.scopes.Add(1)
	}
	c.mu.Unlock()
	if !current {
		return nil, failure("signed_out", "This phone signed out. Sign in again.", nil)
	}
	if hook := afterSwitchDecided.Load(); hook != nil {
		(*hook)(c)
	}
	s.scopeMu.Lock()
	s.workspace, s.scope = w, scope
	s.scopeMu.Unlock()
	s.events.restart()
	c.inventory.clear(scope, true)
	c.closeAllTerminals("Switched to " + w.Name + "; reopen this terminal there.")
	c.cancelAllTransfers("Switched to " + w.Name + "; start this transfer again there.")
	c.restartVPN(s)
	if !c.signedIn(s) { // signed out during the switch: nothing of it is saved, read or announced
		return nil, failure("signed_out", "This phone signed out. Sign in again.", nil)
	}
	c.saveWorkspace(s, w)
	_, _, err := c.refreshInventory(c.lifetime)
	event := map[string]any{"id": w.ID, "name": w.Name}
	if message != "" {
		event["message"] = message
	}
	if err != nil {
		event["error"] = c.shown("workspace", err).text()
	}
	c.emit("workspace", event)
	if err != nil {
		return nil, err
	}
	return map[string]any{"current": w.row()}, nil
}
