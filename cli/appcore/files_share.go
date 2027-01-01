//go:build linux

package appcore

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

// Share links: one for files and folders of a machine's Inbox, whether they were there or go up from this phone first.

// sharing is the link a send ends in. Everything in it is guarded by the transfer's mu.
type sharing struct {
	access   string // private, public or team
	hours    int64
	people   string // who can open a private one after signing in: emails and *@domain, as typed
	tunnelID string // the link the server made, waiting for an edge: trying again waits for it instead of making another
	expires  time.Time
	link     map[string]any // once people can open it
}

// allowed is people as a list. The server's own check has the last word.
func (s *sharing) allowed() ([]string, error) {
	entries := strings.FieldsFunc(strings.ToLower(s.people), func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) })
	if s.access != "private" || len(entries) == 0 {
		return nil, nil
	}
	for _, entry := range entries {
		if _, err := viewerallow.Canonical([]string{entry}); err != nil {
			return nil, failure("invalid_request", entry+" isn't an email. Use name@company.com, or *@company.com for a whole domain.", nil)
		}
	}
	list, err := viewerallow.Canonical(entries)
	if err != nil {
		return nil, failure("invalid_request", "One link takes up to 100 people. For more, use *@company.com for a whole domain.", nil)
	}
	return list, nil
}

func (s *sharing) valid() error {
	if s.access != "public" && s.access != "private" && s.access != "team" || s.hours != 1 && s.hours != 8 && s.hours != 24 {
		return failure("invalid_request", "This share link cannot be made. Update the app.", nil)
	}
	_, err := s.allowed()
	return err
}

func (t *transfer) linkMade() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.share != nil && t.share.tunnelID != ""
}

// shareAs changes who can open the link of a share that failed, and for how long. A link that is made keeps its own.
func (t *transfer) shareAs(access, people string, hours int64) error {
	if t.share == nil || access == "" {
		return nil
	}
	if err := (&sharing{access: access, people: people, hours: hours}).valid(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancel == nil && t.share.tunnelID == "" {
		t.share.access, t.share.people, t.share.hours = access, people, hours
	}
	return nil
}

// runShare sends t's files, then makes the link to them. Files that arrived are not sent again when only the link failed.
func (c *Core) runShare(ctx context.Context, t *transfer) error {
	t.mu.Lock()
	arrived := len(t.paths) > 0
	t.mu.Unlock()
	if !arrived {
		if err := c.runTransfer(ctx, t); err != nil {
			return err
		}
	}
	c.transferEvent(t, "waiting", t.committed(), "Going live…")
	err := c.linkTo(ctx, t)
	var u *userError
	if errors.As(err, &u) {
		return &userError{code: u.code, message: "The files arrived, but there is no link yet. " + u.message, reference: u.reference, cause: u.cause}
	}
	return err
}

// linkTo makes the link to t's files, which are in the machine's Inbox under the names it gave them.
func (c *Core) linkTo(ctx context.Context, t *transfer) error {
	s, err := c.currentSession()
	if err != nil {
		return err
	}
	client, err := c.client(s)
	if err != nil {
		return err
	}
	t.mu.Lock()
	share, paths := *t.share, t.paths
	t.mu.Unlock()
	if share.tunnelID == "" {
		fileIDs, err := c.inboxIDs(t.machineID, paths)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Not cut by Cancel: a link the server made without this phone knowing would be nobody's.
		if share.tunnelID, share.expires, err = shareInbox(context.WithoutCancel(ctx), client, t.machineID, fileIDs, share); err != nil {
			return err
		}
		t.mu.Lock()
		t.share.tunnelID, t.share.expires = share.tunnelID, share.expires
		t.mu.Unlock()
	}
	link, err := shareReady(ctx, client, share.tunnelID, share.expires)
	t.mu.Lock()
	defer t.mu.Unlock()
	if errors.Is(err, api.ErrInboxShareEnded) {
		t.share.tunnelID = "" // the next try makes a new one
	}
	t.share.link = link
	return err
}

// inboxIDs finds the files a machine put at paths in its Inbox.
func (c *Core) inboxIDs(machineID string, paths []string) ([]string, error) {
	listed, err := c.machineInbox(arguments{"machineId": machineID})
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, item := range listed.(map[string]any)["items"].([]map[string]any) {
		ids[item["name"].(string)] = item["id"].(string)
	}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		name := path[strings.LastIndexAny(path, `/\`)+1:]
		if ids[name] == "" {
			return nil, failure("not_found", name+" is not in the machine's Inbox any more. Share it again.", nil)
		}
		out = append(out, ids[name])
	}
	return out, nil
}

// shareFailure is remoteFailure for the share route, whose own refusals read differently: its size cap is the
// server's shared-file limit in the server's words, not the 2 GiB download cap, and an app signed in before inbox:share
// existed has to sign in again to get it.
func shareFailure(step string, err error) error {
	var refused *api.APIError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "file_too_large":
			return failure("file_too_large", refused.ServerMessage, err)
		case "insufficient_scope":
			return failure("forbidden", step+": sign out and sign in again on this phone to share files.", err)
		}
	}
	return remoteFailure(step, err)
}

// sharedTooLarge refuses what is more than one link takes. Without an answer the server's own check decides.
func sharedTooLarge(ctx context.Context, client *api.Client, bytes int64) error {
	if configuration, err := client.ClientConfiguration(ctx); err == nil && bytes > configuration.SharedFileMaxBytes {
		return failure("file_too_large", connectorprotocol.SharedTooLarge(configuration.SharedFileMaxBytes), nil)
	}
	return nil
}

// fitsOneLink is sharedTooLarge for files that are still on this phone.
func (c *Core) fitsOneLink(t *transfer) error {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return err
	}
	defer cancel()
	var total int64
	for i, f := range t.files {
		for _, entry := range t.folders[i].Folder {
			total += max(entry.Size, 0)
		}
		if f == nil {
			continue
		}
		if info, err := f.Stat(); err == nil { // else the send says what is wrong with it
			total += info.Size()
		}
	}
	return sharedTooLarge(ctx, client, total)
}

// shareRules is what the Share dialog's choice of who can open a link depends on: the workspace's default access and
// whether its plan signs browsers in to a public link. What cannot be read leaves the closed default, as in the console.
func (c *Core) shareRules(arguments) (any, error) {
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	access, signIn := "private", false
	if page, err := client.ListWorkspaces(ctx); err == nil {
		current := firstNonEmpty(client.Workspace(), personalWorkspace.ID)
		for _, item := range page.Items {
			if item.ID == current {
				access = firstNonEmpty(string(item.DefaultAccess.Tunnels), access)
			}
		}
	}
	if billing, err := usageBilling(ctx, client); err == nil {
		signIn = billing.BrowserSignInRequired
	}
	if err := done(); err != nil {
		return nil, err
	}
	return map[string]any{"defaultAccess": access, "signInRequired": signIn}, nil
}

// machineInboxShare makes one share link for files and folders of a machine's Inbox, as the console's Share dialog does
// (console/lib/files.ts share, new-tunnel.tsx Starting).
func (c *Core) machineInboxShare(a arguments) (any, error) {
	machineID, share := a.str("machineId"), sharing{access: a.str("accessMode"), people: a.str("people"), hours: a.integer("lifetimeHours")}
	fileIDs, ok := a.inboxFileIDs(connectorprotocol.MaxSharedFiles)
	if machineID == "" || !ok {
		return nil, failure("invalid_request", "This share link cannot be made. Update the app.", nil)
	}
	if err := share.valid(); err != nil {
		return nil, err
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, shareTimeout)
	defer cancel()
	if err := sharedTooLarge(ctx, client, a.integer("bytes")); err != nil {
		return nil, err
	}
	id, expires, err := shareInbox(ctx, client, machineID, fileIDs, share)
	if err != nil {
		return nil, err
	}
	return shareReady(ctx, client, id, expires)
}

const (
	shareTimeout = time.Minute
	shareStep    = "Paperboat could not make a share link"
)

// shareInbox makes the link: a file temporary tunnel until now+hours.
func shareInbox(ctx context.Context, client *api.Client, machineID string, fileIDs []string, share sharing) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, shareTimeout)
	defer cancel()
	expires := serverclock.Now().Add(time.Duration(share.hours) * time.Hour).UTC()
	allowed, err := share.allowed()
	if err != nil {
		return "", expires, err
	}
	id, err := client.ShareMachineInboxFiles(ctx, machineID, fileIDs, share.access, allowed, expires)
	if err != nil {
		return "", expires, shareFailure(shareStep, err)
	}
	return id, expires, nil
}

// shareReady waits, bounded, for the edge to route the link.
func shareReady(ctx context.Context, client *api.Client, id string, expires time.Time) (map[string]any, error) {
	lease, err := client.WaitInboxShare(ctx, id)
	link := publicURL(lease.Endpoint)
	switch {
	case errors.Is(err, api.ErrInboxShareEnded):
		return nil, failure("machine_offline", shareStep+": the machine went offline before the link was ready. Try again when it is back.", err)
	case errors.Is(err, api.ErrInboxShareNotReady), err == nil && link == "":
		return nil, failure("busy", shareStep+": the link is not ready yet. Try again in a minute.", ctx.Err())
	case err != nil:
		return nil, remoteFailure(shareStep, err)
	}
	if lease.UserDeadline != nil {
		expires = lease.UserDeadline.UTC()
	}
	return map[string]any{"id": id, "url": link, "expiresAt": expires.Format(time.RFC3339),
		"access": whoOpens(lease.AccessMode, lease.EffectiveAccess, lease.AllowedViewers, lease.OpenToAccessRules, false)}, nil
}
