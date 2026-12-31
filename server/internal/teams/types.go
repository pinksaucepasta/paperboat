// Package teams owns current team membership and resource permissions. Encrypted
// ENV key custody remains in environment; a role never confers key possession.
package teams

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"regexp"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

var (
	ErrInvalid              = errors.New("invalid team request")
	ErrForbidden            = errors.New("team permission denied")
	ErrNotFound             = errors.New("team resource not found")
	ErrConflict             = errors.New("team changed; refresh and retry")
	ErrMachineAliasConflict = errors.New("machine alias already exists in the destination; rename the machine before transferring it")
	ErrMachinePublication   = errors.New("delete your own tunnels and the public ones on this machine before transferring it")
	ErrMachineTeamResources = errors.New("end the team's tunnels on this machine before moving it to a personal account")
	ErrMachineOtherTeam     = errors.New("a tunnel on this machine belongs to another team or is shared with one; stop sharing it with that team, or delete it (stop it if it is temporary), then move the machine")
	ErrMachineOwnerLeft     = errors.New("the person who enrolled this machine is no longer in the team; remove the machine instead")
	ErrBillingActive        = errors.New("cancel the team subscription before deleting the team")
	ErrExpired              = errors.New("team invitation expired or already used")
	ErrAlreadyMember        = errors.New("this person is already a member of the team")
	ErrLimit                = errors.New("team capacity reached")
	// ErrTerminalProcessChanged is a share of a terminal whose host has since reported another process generation:
	// the share would bind a process that is gone.
	ErrTerminalProcessChanged = errors.New("the terminal session restarted while it was being shared")
	// ErrReceiptTooLarge is a team change whose result is larger than the stored operation receipt bound
	// (MaximumReceiptBytes); nothing was changed. It is a server bound, not a team limit the user reached.
	ErrReceiptTooLarge = errors.New("team operation result is larger than its stored receipt")
	ErrSuspended       = errors.New("team is suspended")
	ErrReservedSlug    = errors.New("team slug 'personal' is reserved for the personal workspace")
)

// MaximumMembers is how many people one team holds (limits.Teams().TeamMembers).
func MaximumMembers() int { return limits.Teams().TeamMembers }

// MaximumInvitations bounds a team's open invitations (limits.Teams().Invitations).
func MaximumInvitations() int { return limits.Teams().Invitations }

// MaximumTeamsPerAccount is how many teams one account may belong to (limits.Teams().TeamsPerAccount).
func MaximumTeamsPerAccount() int { return limits.Teams().TeamsPerAccount }

// LimitError is ErrLimit with the count a client names: Used of Limit held team entries of the
// same group as Kind, refused while adding one of Kind.
type LimitError struct {
	Kind        string
	Used, Limit int
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("team limit reached: %d of %d %s", e.Used, e.Limit, e.Noun())
}
func (e *LimitError) Unwrap() error { return ErrLimit }

// Noun names what Kind counts, for messages: "3 of 3 members".
func (e *LimitError) Noun() string {
	switch e.Kind {
	case "machine":
		return "machines"
	case "terminal_session":
		return "shared terminal sessions"
	case "member":
		return "members"
	case "invitation":
		return "pending invitations"
	case "team":
		return "teams for this account"
	}
	return "tunnels"
}

// CheckResourceCapTx refuses binding one more entry of kind when the team already holds its plan's team ceiling
// for that group (config.PlanLimits, the one place limits live): machines count against Machines, tunnels
// and lazy policies against Publications, shared terminal sessions against BrowserTerminals. Ended
// terminal sessions are inactive; a deleted tunnel and a temporary one that ended keep an active
// binding, so neither counts.
func CheckResourceCapTx(ctx context.Context, tx *db.Tx, team, kind string) error {
	planKind, kinds := planlimits.Publications, []string{"tunnel", "lazy_policy"}
	switch kind {
	case "machine":
		planKind, kinds = planlimits.Machines, []string{"machine"}
	case "terminal_session":
		planKind, kinds = planlimits.BrowserTerminals, []string{"terminal_session"}
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_resource_bindings b WHERE b.team_id=$1 AND b.active AND b.resource_kind=ANY($2)
		AND (b.resource_kind<>'tunnel' OR EXISTS(SELECT 1 FROM tunnels t WHERE t.id=b.resource_id AND t.deleted_at IS NULL AND `+endpoints.UnlapsedTunnel+`))`, team, kinds).Scan(&count); err != nil {
		return err
	}
	limit, err := planlimits.TeamCeilingFor(ctx, tx, team, planKind)
	if err != nil {
		return err
	}
	if count >= limit {
		return &LimitError{Kind: kind, Used: count, Limit: limit}
	}
	return nil
}

// MaximumOperationReceipts bounds exact stored-result/digest reconciliation to 4096 operations
// per account. Older requests still cannot repeat effects: team generations,
// permanent team IDs and single-use invitations reject stale requests. Clients
// refresh current team state after Conflict, Expired or NotFound.
const MaximumOperationReceipts = 4096
const MaximumReceiptBytes = 1024
const MaximumInvitationHistory = 4096
const MaximumCounter uint64 = 9007199254740991

type Member struct {
	Email                string    `json:"email"`
	DisplayName          string    `json:"display_name"`
	JoinedAt             time.Time `json:"joined_at"`
	AccountID            string    `json:"account_id"`
	MembershipGeneration uint64    `json:"membership_generation"`
	Role                 string    `json:"role"`
	Active               bool      `json:"active"`
	// DirectoryManaged: the company directory owns this member's membership.
	DirectoryManaged bool `json:"directory_managed"`
	// DirectoryRole: a mapped group gives this member's role; any other role is changed here.
	DirectoryRole bool `json:"directory_role"`
	// SSOExempt: may reach a Require-SSO team without SSO (break-glass).
	SSOExempt bool `json:"sso_exempt"`
}
type Grant struct {
	AccountID    string `json:"account_id"`
	ResourceKind string `json:"resource_kind"`
	ResourceID   string `json:"resource_id"`
	Permission   string `json:"permission"`
	Generation   uint64 `json:"generation"`
	Active       bool   `json:"active"`
}
type Team struct {
	DisplayName  string `json:"display_name"`
	Name         string `json:"name"`
	ENVStatus    string `json:"env_status"`
	TeamID       string `json:"team_id"`
	OwnerAccount string `json:"owner_account"`
	Generation   uint64 `json:"generation"`
	Deleted      bool   `json:"deleted"`
	Suspended    bool   `json:"suspended"`
	// Members, Grants and Machines are read in full for a write's authorization and never sent: clients page
	// them (Service.Members, Grants, Machines) and read the totals below.
	Members      []Member         `json:"-"`
	Grants       []Grant          `json:"-"`
	Machines     []MachineBinding `json:"-"`
	MemberCount  int              `json:"member_count"`
	GrantCount   int              `json:"grant_count"`
	MachineCount int              `json:"machine_count"`
	policy       teamPolicy       // for ViewFor
	storedGrants map[string]int   // stored grants per account, for ViewFor
	// MyRole is the viewer's role in the team ("" when not a current member).
	MyRole string `json:"my_role,omitempty"`
	// ApproveNewMachines: machines that members add wait for an owner or admin (approve_new_machines in the policy file).
	ApproveNewMachines bool `json:"approve_new_machines"`
	// AllowPrivateAccess: members may reach the ports of machines shared into the team, given a
	// private_access grant. Off until an owner or admin turns it on.
	AllowPrivateAccess bool `json:"allow_private_access"`
	// ENVNamesListable: commands on the team's machines may list the names (never values) of the team workspace's ENV.
	ENVNamesListable bool `json:"env_names_listable"`
	// SSORequired: members reach the team only after a recent SSO sign-in (PLAN F19-04).
	SSORequired bool `json:"sso_required"`
	// SSOSignedIn tells the viewer whether their SSO sign-in currently satisfies the team.
	SSOSignedIn *bool `json:"sso_signed_in,omitempty"`
	// MachineRequests are machines waiting for (or refused by) an owner or admin.
	MachineRequests       []MachineAdmission     `json:"machine_requests"`
	MachineGrants         []MachineGrant         `json:"machine_grants"`
	TerminalSessionGrants []TerminalSessionGrant `json:"terminal_session_grants"`
}
type TerminalSessionGrant struct {
	TerminalSessionID string `json:"terminal_session_id"`
	Audience          string `json:"audience"`
	AccountID         string `json:"account_id,omitempty"`
	Role              string `json:"role"`
	Generation        uint64 `json:"generation"`
	Active            bool   `json:"active"`
}
type TerminalSessionGrantRequest struct {
	OperationID        string `json:"operation_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	TerminalSessionID  string `json:"terminal_session_id"`
	Audience           string `json:"audience"`
	AccountID          string `json:"account_id"`
	Role               string `json:"role"`
	Active             bool   `json:"active"`
	RuntimeGeneration  uint64 `json:"-"`
}
type TerminalSessionDecision struct {
	TeamID               string `json:"team_id"`
	SessionID            string `json:"session_id"`
	Role                 string `json:"role"`
	TargetKind           string `json:"target_kind"`
	TargetID             string `json:"target_id"`
	MachineID            string `json:"machine_id"`
	OwnerAccount         string `json:"owner_account"`
	TeamGeneration       uint64 `json:"team_generation"`
	MembershipGeneration uint64 `json:"membership_generation"`
	BindingGeneration    uint64 `json:"binding_generation"`
	GrantGeneration      uint64 `json:"grant_generation"`
	ProcessGeneration    uint64 `json:"process_generation"`
}
type CreateRequest struct {
	Name        string `json:"name,omitempty"`
	OperationID string `json:"operation_id"`
	TeamID      string `json:"team_id"`
}
type MutationRequest struct {
	Name               string `json:"name,omitempty"`
	OperationID        string `json:"operation_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	Action             string `json:"action"`
	AccountID          string `json:"account_id"`
	Role               string `json:"role"`
	Confirmation       string `json:"confirmation"`
	// AllowPrivateAccess is the value for the private_access action.
	AllowPrivateAccess *bool `json:"allow_private_access,omitempty"`
	// ENVNamesListable is the value for the env_names action.
	ENVNamesListable *bool `json:"env_names_listable,omitempty"`
}
type InviteRequest struct {
	Role               string `json:"role,omitempty"`
	Email              string `json:"email,omitempty"`
	OperationID        string `json:"operation_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	AccountID          string `json:"account_id,omitempty"`
}
type AcceptRequest struct {
	OperationID string `json:"operation_id"`
}
type Invitation struct {
	Email        string    `json:"email,omitempty"`
	InvitationID string    `json:"invitation_id"`
	TeamID       string    `json:"team_id"`
	AccountID    string    `json:"account_id"`
	Role         string    `json:"role"`
	ExpiresAt    time.Time `json:"expires_at"`
	Generation   uint64    `json:"generation"`
	// Resent: the recipient already had this pending invitation; it was refreshed and re-sent.
	Resent bool `json:"resent,omitempty"`
	// URL is the link to send by hand, on a server with its own accounts and without a mail server. It is told once and is
	// in no receipt: invite again for a new one.
	URL string `json:"url,omitempty"`
}
type GrantRequest struct {
	OperationID        string `json:"operation_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	AccountID          string `json:"account_id"`
	ResourceKind       string `json:"resource_kind"`
	ResourceID         string `json:"resource_id"`
	Permission         string `json:"permission"`
	Active             bool   `json:"active"`
}
type AttachRequest struct {
	OperationID        string `json:"operation_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	ResourceKind       string `json:"resource_kind"`
	ResourceID         string `json:"resource_id"`
	Active             bool   `json:"active"`
}
type Decision struct {
	TeamID               string `json:"team_id"`
	AccountID            string `json:"account_id"`
	Role                 string `json:"role"`
	TeamGeneration       uint64 `json:"team_generation"`
	MembershipGeneration uint64 `json:"membership_generation"`
	GrantGeneration      uint64 `json:"grant_generation"`
	BindingGeneration    uint64 `json:"binding_generation"`
	ResourceKind         string `json:"resource_kind"`
	ResourceID           string `json:"resource_id"`
	Permission           string `json:"permission"`
}

var identifierExpression = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func validID(s string) bool {
	return len(s) > 0 && len(s) <= 128 && identifierExpression.MatchString(s)
}

func member(t Team, account string) (Member, bool) {
	if t.Suspended {
		return Member{}, false
	}
	return currentMember(t, account)
}

// Current membership allows reading recovery state even while access is suspended.
func currentMember(t Team, account string) (Member, bool) {
	for _, m := range t.Members {
		if m.AccountID == account && m.Active {
			return m, true
		}
	}
	return Member{}, false
}

// policyResourceAction reports whether the team policy, not a grant row, decides permission on
// a resource of kind: inspect and replay on tunnels.
func policyResourceAction(kind, permission string) bool {
	return kind == "tunnel" && (permission == "inspect" || permission == "replay")
}

// permits reports whether a stored grant permission satisfies a wanted action.
// Inspector actions are exact-match only: login, membership, viewing (use),
// management (manage) and machine connectivity imply neither inspect nor
// replay, and inspect does not imply replay.
func permits(kind, granted, wanted string) bool {
	if kind == "env" {
		return (wanted == "read" && (granted == "read" || granted == "write")) || (wanted == "write" && granted == "write")
	}
	if wanted == "inspect" || wanted == "replay" {
		return kind == "tunnel" && granted == wanted
	}
	return (kind == "tunnel" || kind == "lazy_policy") && ((wanted == "use" && (granted == "use" || granted == "manage")) || (wanted == "manage" && granted == "manage"))
}

// Team IDs are also hostname labels; account and resource IDs are opaque.
func validTeamSlug(s string) bool {
	if s == "personal" {
		return false
	}
	if len(s) < 1 || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}
