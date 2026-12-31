package usermachines

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// SessionPerson names someone who may be attached to a terminal. The machine says who is, by these ids and only to the
// viewer (shared/terminaldetails); the names are the server's own. Only the session's owner gets accounts and emails.
type SessionPerson struct {
	// AccountID is an account, or the guest session of someone who joined with the code; for who does not manage the
	// session, somebody else's is their terminaldetails.PersonID.
	AccountID string `json:"account_id"`
	// Kind is "member" for a signed-in account and "guest" for someone who joined with the code.
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
	// SignedIn is a guest named by the account they were signed in to, not by themselves.
	SignedIn bool   `json:"signed_in,omitempty"`
	Email    string `json:"email,omitempty"`
}

// The people the server let into the terminal: its owner, guests who joined with the code, browsers whose ticket was
// used (kept while attached, retention.go) and team members with an open native session. An email needs a reason the
// owner may already know it: their own, a shared team, or an address they allow-listed for this terminal.
const terminalPeopleSQL = `
SELECT ids.id,
       CASE WHEN g.id IS NOT NULL THEN 'guest' ELSE 'member' END,
       coalesce(g.display_name, u.display_name, ''),
       coalesce(g.signed_in, false),
       CASE WHEN u.id IS NULL THEN ''
            WHEN u.id = $1 THEN u.primary_email
            WHEN EXISTS (SELECT 1 FROM team_members viewer JOIN team_members other ON other.team_id = viewer.team_id
                         WHERE viewer.account_id = $1 AND viewer.active AND other.account_id = u.id AND other.active) THEN u.primary_email
            WHEN u.email_verified AND EXISTS (
                 SELECT 1 FROM terminal_browser_access_policies p
                 WHERE p.terminal_session_id = $2 AND p.audience = 'specific_emails'
                   AND (lower(u.primary_email) = ANY (p.allowed_emails) OR ('*@' || split_part(lower(u.primary_email), '@', 2)) = ANY (p.allowed_emails))) THEN u.primary_email
            ELSE '' END
FROM (SELECT $1::text id
      UNION SELECT id FROM terminal_guest_sessions WHERE terminal_session_id = $2
      UNION SELECT user_id FROM browser_terminal_tickets WHERE terminal_session_id = $2 AND consumed_at IS NOT NULL AND user_id IS NOT NULL
      UNION SELECT user_id FROM user_machine_access_sessions WHERE terminal_session_id = $2 AND state = 'active') AS ids(id)
LEFT JOIN terminal_guest_sessions g ON g.id = ids.id AND g.terminal_session_id = $2
LEFT JOIN users u ON u.id = ids.id AND g.id IS NULL
ORDER BY ids.id LIMIT 512`

// terminalPeople names the people of owner's session to viewer, an account or a guest session in it.
func (s *Service) terminalPeople(ctx context.Context, owner, viewer, sessionID string) ([]SessionPerson, error) {
	rows, err := s.db.Pool().Query(ctx, terminalPeopleSQL, owner, sessionID)
	if err != nil {
		return nil, err
	}
	people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SessionPerson])
	if err != nil || viewer == owner {
		return people, err
	}
	for i := range people {
		person := &people[i]
		if person.Email = ""; strings.Contains(person.DisplayName, "@") { // an address somebody took for their name
			person.DisplayName = ""
		}
		if person.AccountID != viewer {
			person.AccountID = terminaldetails.PersonID(sessionID, person.AccountID)
		}
	}
	return people, nil
}
