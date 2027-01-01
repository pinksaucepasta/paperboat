package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func (c *Client) SharedTerminalConnectionDescriptor(ctx context.Context, sessionID string) (ConnectionDescriptor, error) {
	if sessionID == "" || c.sourceMachineID == "" {
		return ConnectionDescriptor{}, errors.New("session and enrolled source machine are required")
	}
	var out ConnectionDescriptor
	err := c.do(ctx, http.MethodPost, "/v1/terminal-sessions/"+url.PathEscape(sessionID)+"/connection-descriptor", map[string]string{"source_machine_id": c.sourceMachineID}, &out)
	if err == nil {
		err = NormalizeConnectionDescriptor(&out)
	}
	return out, err
}

// TerminalTicket opens one shared terminal through the edge, once.
type TerminalTicket struct {
	StreamURL       string   `json:"stream_url"`
	Subprotocols    []string `json:"subprotocols"`
	Role            string   `json:"role"`
	MachineID       string   `json:"machine_id"`
	OwnerAccountID  string   `json:"owner_account_id"`
	RootKeyID       string   `json:"root_key_id"`
	RootPublicKey   string   `json:"root_public_key"`
	RootFingerprint string   `json:"root_fingerprint"`
}

// TerminalTicket asks for a ticket for the attachment's key, by this account or, with a guest's token, by that alone.
func (c *Client) TerminalTicket(ctx context.Context, sessionID, guestToken, keySHA256 string) (TerminalTicket, error) {
	var out TerminalTicket
	action, in := "browser-ticket", map[string]string{"browser_public_key_sha256": keySHA256}
	if guestToken != "" {
		action, in["guest_token"] = "guest-browser-ticket", guestToken
	}
	err := c.do(ctx, http.MethodPost, "/v1/terminal-sessions/"+url.PathEscape(sessionID)+"/"+action, in, &out)
	return out, err
}

// JoinTerminalWithCode makes a guest of whoever has the terminal's code and returns the guest's token.
func (c *Client) JoinTerminalWithCode(ctx context.Context, sessionID, code string) (string, error) {
	var out struct {
		GuestToken string `json:"guest_token"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/terminal-sessions/"+url.PathEscape(sessionID)+"/code-join", map[string]string{"code": code}, &out)
	if err == nil && out.GuestToken == "" {
		err = errors.New("the server's answer to the code has no token")
	}
	return out.GuestToken, err
}

type SharedTerminalParticipant struct {
	AttachmentID string `json:"attachment_id"`
	AccountID    string `json:"account_id"`
	ClientID     string `json:"client_id"`
	Role         string `json:"role"`
	Kind         string `json:"kind"` // "member", or "guest" for someone who joined with the code
	DisplayName  string `json:"display_name,omitempty"`
	SignedIn     bool   `json:"signed_in,omitempty"` // a guest named by their account, not by themselves
	Typing       bool   `json:"typing,omitempty"`    // right now
}
type TerminalSharingGrant struct {
	Audience   string `json:"audience"`
	AccountID  string `json:"account_id,omitempty"`
	Role       string `json:"role"`
	Active     bool   `json:"active"`
	Generation uint64 `json:"generation"`
}

// SharedTerminalSession is a session of the catalog. Its title, folders, program and participants come from its machine
// (Describe); the server does not know them.
type SharedTerminalSession struct {
	Title             string `json:"title"`
	CurrentDirectory  string `json:"current_directory,omitempty"`
	ForegroundProcess string `json:"foreground_process,omitempty"`
	// Status is what its program says about its work; absent when it says nothing.
	Status       *terminaldetails.Status `json:"status,omitempty"`
	StartedIn    string                  `json:"started_in"`
	Machine      string                  `json:"machine"`
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Named        bool                    `json:"named"` // a person chose Name
	State        string                  `json:"state"`
	InUse        bool                    `json:"in_use"` // somebody is attached, where this account may know
	IsDefault    bool                    `json:"is_default"`
	LastActiveAt *time.Time              `json:"last_active_at"`
	CreatedAt    time.Time               `json:"created_at"`
	UpdatedAt    time.Time               `json:"updated_at"`
	Target       struct {
		Kind              string `json:"kind"`
		ID                string `json:"id"`
		Name              string `json:"name"`
		MachineID         string `json:"machine_id"`
		MachineGeneration uint64 `json:"machine_generation"`
		Status            string `json:"status"`
		Reason            string `json:"reason"`
	} `json:"target"`
	OwnerAccount string `json:"owner_account"`
	OwnerTeamID  string `json:"owner_team_id"` // the team it was opened in; empty: Personal
	CanManage    bool   `json:"can_manage"`
	Role         string `json:"role"`
	// BrowserOnly: shared by email. It opens through the edge alone, in the console or with pb session join.
	BrowserOnly bool `json:"browser_only"`
	Sharing     struct {
		Generation          uint64                 `json:"generation"`
		TeamID              string                 `json:"team_id"`
		Audience            string                 `json:"audience"`
		Grants              []TerminalSharingGrant `json:"grants"`
		RecentOutputWarning string                 `json:"recent_output_warning"`
	} `json:"sharing"`
	Participants []SharedTerminalParticipant `json:"participants"`
	// People names who may be attached; the machine says who is, by the same ID.
	People                []SharedTerminalParticipant `json:"people,omitempty"`
	ParticipantsAvailable bool                        `json:"participants_available"`
}

// Describe adds what the machine says about the session.
func (s *SharedTerminalSession) Describe(details terminaldetails.Session) {
	s.Status = details.Status
	s.Title, s.StartedIn, s.CurrentDirectory, s.ForegroundProcess = details.Title, details.StartedIn, details.CurrentDirectory, details.ForegroundProcess
	if details.Participants == nil {
		return
	}
	s.State, s.ParticipantsAvailable = attachedState(s.State, len(*details.Participants)), true
	for _, p := range *details.Participants {
		one := SharedTerminalParticipant{AttachmentID: p.AttachmentID, AccountID: p.AccountID, ClientID: p.ClientID, Role: p.Role, Typing: p.Typing}
		if i := slices.IndexFunc(s.People, func(person SharedTerminalParticipant) bool { return person.AccountID == p.AccountID }); i >= 0 {
			one.Kind, one.DisplayName, one.SignedIn = s.People[i].Kind, s.People[i].DisplayName, s.People[i].SignedIn
		}
		s.Participants = append(s.Participants, one)
	}
}

// Describe adds what the machine says about the session.
func (s *TerminalSession) Describe(details terminaldetails.Session) {
	s.Status = details.Status
	s.Title, s.StartedIn, s.CurrentDirectory, s.ForegroundProcess = details.Title, details.StartedIn, details.CurrentDirectory, details.ForegroundProcess
	if details.Columns > 0 && details.Rows > 0 {
		s.Columns, s.Rows = &details.Columns, &details.Rows
	}
	if details.Participants != nil {
		count := len(*details.Participants)
		s.State, s.AttachedCount = attachedState(s.State, count), &count
	}
}

// attachedState is a session that its machine described: it runs, with or without someone attached.
func attachedState(state string, attached int) string {
	switch {
	case state != "running" && state != "unavailable":
		return state // closing: the machine still has it
	case attached > 0:
		return "attached"
	default:
		return "detached"
	}
}

// TerminalDetailGrants asks the server for the right to ask the machines of sessions what they show.
func (c *Client) TerminalDetailGrants(ctx context.Context, sessions []string) ([]terminaldetails.Grant, error) {
	var out []terminaldetails.Grant
	for page := range slices.Chunk(sessions, 200) {
		var answer struct {
			Grants []terminaldetails.Grant `json:"grants"`
		}
		if err := c.do(ctx, http.MethodPost, "/v1/terminal-sessions/details", map[string]any{"session_ids": page, "source_machine_id": c.sourceMachineID}, &answer); err != nil {
			return nil, err
		}
		out = append(out, answer.Grants...)
	}
	return out, nil
}

type TerminalSharingMutation struct {
	OperationID        string `json:"operation_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	TeamID             string `json:"team_id,omitempty"`
	Audience           string `json:"audience,omitempty"`
	AccountID          string `json:"account_id,omitempty"`
	Role               string `json:"role,omitempty"`
	Active             bool   `json:"active,omitempty"`
}

func (c *Client) SharedTerminalSessions(ctx context.Context) ([]SharedTerminalSession, error) {
	return c.SharedTerminalSessionsFiltered(ctx, nil)
}

// SharedTerminalSessionsPage reads at most maxItems catalog sessions and the server's total.
func (c *Client) SharedTerminalSessionsPage(ctx context.Context, filters url.Values, maxItems int) ([]SharedTerminalSession, int, error) {
	return collectOffsetInventoryPage[SharedTerminalSession](ctx, c, "/v1/terminal-sessions", filters, maxItems)
}

func (c *Client) SharedTerminalSessionsFiltered(ctx context.Context, filters url.Values) ([]SharedTerminalSession, error) {
	return collectOffsetInventory[SharedTerminalSession](ctx, c, "/v1/terminal-sessions", filters)
}

func (c *Client) TerminalSharing(ctx context.Context, id string) (SharedTerminalSession, error) {
	var out SharedTerminalSession
	err := c.do(ctx, http.MethodGet, "/v1/terminal-sessions/"+url.PathEscape(id)+"/sharing", nil, &out)
	return out, err
}
func (c *Client) GrantTerminalSharing(ctx context.Context, id string, in TerminalSharingMutation) (SharedTerminalSession, error) {
	var out SharedTerminalSession
	err := c.do(ctx, http.MethodPost, "/v1/terminal-sessions/"+url.PathEscape(id)+"/sharing", in, &out)
	return out, err
}
func (c *Client) EndTerminalSharing(ctx context.Context, id string, in TerminalSharingMutation) (SharedTerminalSession, error) {
	var out SharedTerminalSession
	err := c.do(ctx, http.MethodDelete, "/v1/terminal-sessions/"+url.PathEscape(id)+"/sharing", in, &out)
	return out, err
}

// SetTerminalParticipantRole lets one person in the terminal, or a guest of its join code, type or only watch.
func (c *Client) SetTerminalParticipantRole(ctx context.Context, id, account, role string) (SharedTerminalSession, error) {
	var out SharedTerminalSession
	in := map[string]any{"role": role, "confirm_interactive_access": role == "interactive"}
	err := c.do(ctx, http.MethodPut, "/v1/terminal-sessions/"+url.PathEscape(id)+"/participants/"+url.PathEscape(account)+"/role", in, &out)
	return out, err
}
func (c *Client) RemoveTerminalParticipant(ctx context.Context, id, account string, in TerminalSharingMutation) (SharedTerminalSession, error) {
	var out SharedTerminalSession
	err := c.do(ctx, http.MethodPost, "/v1/terminal-sessions/"+url.PathEscape(id)+"/participants/"+url.PathEscape(account)+"/remove", in, &out)
	return out, err
}
