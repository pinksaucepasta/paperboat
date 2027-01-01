package signin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

const maxProviders = 20

// Settings is the Sign-in page of the admin panel.
type Settings struct {
	Rules       signinrules.Rules `json:"rules"`
	YourAddress string            `json:"your_address"`
	Mail        bool              `json:"mail"`
	// PasswordOnly is how many people could not sign in any more with passwords off.
	PasswordOnly int `json:"password_only"`
	// Waiting is how many people wait for approval.
	Waiting int `json:"waiting"`
}

const countPeople = `SELECT count(*) FILTER (WHERE ` + signinrules.PasswordOnly + `),count(*) FILTER (WHERE u.status='waiting') FROM paperboat.users u`

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	rules, err := signinrules.Read(ctx, s.Store.Pool())
	if err != nil {
		return Settings{}, err
	}
	out := Settings{Rules: rules, YourAddress: audit.ClientFrom(ctx).IP}
	if out.Mail, err = transactionalmail.On(ctx, s.Store.Pool()); err != nil {
		return Settings{}, err
	}
	err = s.Store.Pool().QueryRow(ctx, countPeople).Scan(&out.PasswordOnly, &out.Waiting)
	return out, err
}

func adminEventTx(ctx context.Context, tx *db.Tx, admin, event, kind, id string, changes ...audit.Change) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: event, ResourceType: kind, ResourceID: id, Changes: changes})
}

// SaveRules stores the rules unless they lock out whoever saves them, or every admin: who turns passwords off has a provider of their own. confirmed: everyone may register and
// joins a team, and the admin said yes to that.
func (s *Service) SaveRules(ctx context.Context, admin string, rules signinrules.Rules, confirmed bool) (Settings, error) {
	rules, err := rules.Clean()
	if err != nil {
		return Settings{}, err
	}
	address := audit.ClientFrom(ctx).IP
	if !rules.AdminFrom(address) || !rules.SignInFrom(address) {
		return Settings{}, ErrLocksYouOut
	}
	if rules.Registrations == signinrules.RegistrationsEveryone && rules.JoinTeamID != "" && !confirmed {
		return Settings{}, ErrEveryoneJoins
	}
	out := Settings{Rules: rules, YourAddress: address}
	if out.Mail, err = transactionalmail.On(ctx, s.Store.Pool()); err != nil {
		return Settings{}, err
	}
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockSettingsTx(ctx, tx); err != nil {
			return err
		}
		before, err := signinrules.Read(ctx, tx)
		if err != nil {
			return err
		}
		if before.Password && !rules.Password {
			var connected bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operator_accounts a JOIN user_identities i ON i.user_id=a.user_id
 JOIN sign_in_providers p ON i.provider='oidc:'||p.id AND p.enabled WHERE a.id=$1)`, admin).Scan(&connected); err != nil {
				return err
			}
			if !connected {
				return ErrConnectFirst
			}
		}
		if rules.JoinTeamID != "" {
			var usable bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM teams WHERE team_id=$1 AND deleted_at IS NULL)`, rules.JoinTeamID).Scan(&usable); err != nil {
				return err
			}
			if !usable {
				return ErrTeamNotFound
			}
		}
		if err = signinrules.Store(ctx, tx, rules, admin); err != nil {
			return err
		}
		if before.SessionDays != rules.SessionDays {
			// The length counts from the sign-in, so it holds for the sign-ins there are.
			if _, err = tx.Exec(ctx, `UPDATE sessions SET expires_at=created_at+$1*interval '1 day' WHERE revoked_at IS NULL AND expires_at>now()`, rules.SessionDays); err != nil {
				return err
			}
		}
		if err = tx.QueryRow(ctx, countPeople).Scan(&out.PasswordOnly, &out.Waiting); err != nil {
			return err
		}
		return adminEventTx(ctx, tx, admin, "sign_in.rules_changed", "sign_in", "sign-in", ruleChanges(before, rules)...)
	})
	return out, err
}

// lockSettingsTx lets one change to how admins sign in be judged at a time: two at once could each leave the other's way.
func lockSettingsTx(ctx context.Context, tx *db.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sign-in-settings',0))`)
	return err
}

func ruleChanges(before, after signinrules.Rules) (out []audit.Change) {
	yes := map[bool]string{true: "on", false: "off"}
	list := func(l []string) string {
		text := strings.Join(l, ", ")
		return text[:min(len(text), 400)]
	}
	for _, c := range [][3]string{
		{"registrations", before.Registrations, after.Registrations}, {"registration_list", list(before.RegistrationList), list(after.RegistrationList)},
		{"automatic_approval", yes[before.AutomaticApproval], yes[after.AutomaticApproval]},
		{"join_team", before.JoinTeamID, after.JoinTeamID}, {"team_creation", before.TeamCreation, after.TeamCreation},
		{"password", yes[before.Password], yes[after.Password]}, {"second_factor_required", yes[before.SecondFactorRequired], yes[after.SecondFactorRequired]},
		{"session_length", before.Lifetime().String(), after.Lifetime().String()},
		{"sign_in_ranges", list(before.SignInRanges), list(after.SignInRanges)}, {"admin_ranges", list(before.AdminRanges), list(after.AdminRanges)},
	} {
		if c[1] != c[2] {
			out = append(out, audit.Change{Field: c[0], Before: c[1], After: c[2]})
		}
	}
	return out
}

// ProviderInput is a provider as an admin enters it. A nil ClientSecret keeps the stored one.
type ProviderInput struct {
	ID            string  `json:"provider_id,omitempty"`
	Name          string  `json:"name"`
	Issuer        string  `json:"issuer"`
	ClientID      string  `json:"client_id"`
	ClientSecret  *string `json:"client_secret"`
	On            bool    `json:"on"`
	Registrations bool    `json:"registrations"`
	TrustsEmail   bool    `json:"trusts_email"`
}

// NextProvider is a fresh ID with the addresses it gives, so an admin can register them before saving.
type NextProvider struct {
	ID               string `json:"provider_id"`
	CallbackURL      string `json:"callback_url"`
	AdminCallbackURL string `json:"admin_callback_url"`
	SignOutURL       string `json:"sign_out_url"`
}

// ProviderList is the configured providers and a fresh ID for the next one.
type ProviderList struct {
	Items []Provider   `json:"items"`
	Next  NextProvider `json:"next"`
}

func newProviderID() string {
	id := make([]byte, 8)
	_, _ = rand.Read(id) // never fails
	return hex.EncodeToString(id)
}

func validProviderID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Provider is a provider without its secret, with the addresses to enter there.
type Provider struct {
	ID               string `json:"provider_id"`
	Name             string `json:"name"`
	Issuer           string `json:"issuer"`
	ClientID         string `json:"client_id"`
	On               bool   `json:"on"`
	Registrations    bool   `json:"registrations"`
	TrustsEmail      bool   `json:"trusts_email"`
	CallbackURL      string `json:"callback_url"`
	AdminCallbackURL string `json:"admin_callback_url"`
	SignOutURL       string `json:"sign_out_url"`
}

func (s *Service) view(p provider) Provider {
	return Provider{ID: p.id, Name: p.name, Issuer: p.issuer, ClientID: p.clientID, On: p.enabled, Registrations: p.registrations, TrustsEmail: p.trustsEmail,
		CallbackURL: s.callbackURL(p.id, PurposeSignIn), AdminCallbackURL: s.callbackURL(p.id, PurposeAdminPanel), SignOutURL: s.signOutURL(p.id)}
}

func (s *Service) Providers(ctx context.Context) (ProviderList, error) {
	rows, err := s.Store.Pool().Query(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers ORDER BY name,id LIMIT $1`, maxProviders)
	if err != nil {
		return ProviderList{}, err
	}
	defer rows.Close()
	items := []Provider{}
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return ProviderList{}, err
		}
		items = append(items, s.view(p))
	}
	id := newProviderID()
	return ProviderList{
		Items: items,
		Next: NextProvider{
			ID:               id,
			CallbackURL:      s.callbackURL(id, PurposeSignIn),
			AdminCallbackURL: s.callbackURL(id, PurposeAdminPanel),
			SignOutURL:       s.signOutURL(id),
		},
	}, rows.Err()
}

func (s *Service) cleanProvider(ctx context.Context, in ProviderInput) (p provider, err error) {
	p = provider{name: strings.TrimSpace(in.Name), issuer: strings.TrimSpace(in.Issuer), clientID: strings.TrimSpace(in.ClientID), enabled: in.On, registrations: in.Registrations, trustsEmail: in.TrustsEmail}
	if _, err = cleanName(p.name); err != nil || s.client(p, PurposeSignIn).Validate() != nil {
		return p, ErrInvalid
	}
	if in.ClientSecret != nil && *in.ClientSecret != "" {
		if len(*in.ClientSecret) > 1024 {
			return p, ErrInvalid
		}
		if p.secret, err = secrets.Encrypt(s.Key, *in.ClientSecret); err != nil {
			return p, err
		}
	}
	// Reached before it is stored: a typing mistake shows here, and not at the next person's sign-in.
	return p, providerError(s.OIDC.Check(ctx, p.issuer))
}

func (s *Service) AddProvider(ctx context.Context, admin string, in ProviderInput) (Provider, error) {
	id := in.ID
	if id == "" {
		id = newProviderID()
	} else if !validProviderID(id) {
		return Provider{}, ErrInvalid
	}
	p, err := s.cleanProvider(ctx, in)
	if err != nil {
		return Provider{}, err
	}
	p.id = id
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockSettingsTx(ctx, tx); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sign_in_providers WHERE id=$1)`, p.id).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrProviderIDTaken
		}
		tag, err := tx.Exec(ctx, `INSERT INTO sign_in_providers(id,name,issuer,client_id,client_secret_cipher,enabled,registrations,trusts_email) SELECT $1,$2,$3,$4,$5,$6,$7,$8 WHERE (SELECT count(*) FROM sign_in_providers)<$9`,
			p.id, p.name, p.issuer, p.clientID, nilIfEmpty(p.secret), p.enabled, p.registrations, p.trustsEmail, maxProviders)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrInvalid
		}
		return adminEventTx(ctx, tx, admin, "sign_in.provider_added", "sign_in_provider", p.id, audit.Change{Field: "issuer", After: p.issuer})
	})
	return s.view(p), err
}

func nilIfEmpty(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

// UpdateProvider changes a provider. Another issuer has other people behind the same subjects, so everybody's connection to
// it ends then.
func (s *Service) UpdateProvider(ctx context.Context, admin, id string, in ProviderInput) (Provider, error) {
	p, err := s.cleanProvider(ctx, in)
	if err != nil {
		return Provider{}, err
	}
	p.id = id
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockSettingsTx(ctx, tx); err != nil {
			return err
		}
		before, err := scanProvider(tx.QueryRow(ctx, `SELECT `+providerColumns+` FROM sign_in_providers WHERE id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		secret := p.secret
		if in.ClientSecret == nil {
			if before.issuer != p.issuer && len(before.secret) > 0 {
				return ErrInvalid // the stored secret must not go to another issuer
			}
			secret = before.secret
		}
		if !p.enabled || before.issuer != p.issuer {
			if err = adminStaysTx(ctx, tx, id); err != nil {
				return err
			}
		}
		if before.issuer != p.issuer {
			if err = forgetProviderTx(ctx, tx, id); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE sign_in_providers SET name=$2,issuer=$3,client_id=$4,client_secret_cipher=$5,enabled=$6,registrations=$7,trusts_email=$8 WHERE id=$1`,
			id, p.name, p.issuer, p.clientID, nilIfEmpty(secret), p.enabled, p.registrations, p.trustsEmail); err != nil {
			return err
		}
		yes := map[bool]string{true: "on", false: "off"}
		changes := []audit.Change{}
		for _, c := range [][3]string{{"name", before.name, p.name}, {"issuer", before.issuer, p.issuer}, {"client_id", before.clientID, p.clientID}, {"on", yes[before.enabled], yes[p.enabled]},
			{"registrations", yes[before.registrations], yes[p.registrations]}, {"trusts_email", yes[before.trustsEmail], yes[p.trustsEmail]}} {
			if c[1] != c[2] {
				changes = append(changes, audit.Change{Field: c[0], Before: c[1], After: c[2]})
			}
		}
		return adminEventTx(ctx, tx, admin, "sign_in.provider_changed", "sign_in_provider", id, changes...)
	})
	return s.view(p), err
}

func (s *Service) RemoveProvider(ctx context.Context, admin, id string) error {
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockSettingsTx(ctx, tx); err != nil {
			return err
		}
		if err := adminStaysTx(ctx, tx, id); err != nil {
			return err
		}
		if err := forgetProviderTx(ctx, tx, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM sign_in_providers WHERE id=$1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return adminEventTx(ctx, tx, admin, "sign_in.provider_removed", "sign_in_provider", id)
	})
}

// adminStaysTx refuses to take away a provider while passwords are off and no admin uses another one.
func adminStaysTx(ctx context.Context, tx *db.Tx, without string) error {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil || rules.Password {
		return err
	}
	found, err := operatorauth.AdminWithProviderTx(ctx, tx, without)
	if err == nil && !found {
		return ErrLastAdminSignIn
	}
	return err
}

func forgetProviderTx(ctx context.Context, tx *db.Tx, id string) error {
	for _, query := range []string{`DELETE FROM user_identities WHERE provider='oidc:'||$1`, `DELETE FROM sign_in_provider_trips WHERE provider_id=$1`} {
		if _, err := tx.Exec(ctx, query, id); err != nil {
			return err
		}
	}
	return nil
}

// Handover is a link that was mailed, or that the admin sends by hand.
type Handover struct {
	URL       string    `json:"url,omitempty"`
	Mailed    bool      `json:"mailed"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Invite invites somebody to the server, and into a team when one is named.
func (s *Service) Invite(ctx context.Context, admin, email, team, role string) (Handover, error) {
	var out Handover
	err := s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		out = Handover{ExpiresAt: time.Now().Add(signinlinks.InviteLifetime)}
		if out.Mailed, err = transactionalmail.OnTx(ctx, tx); err != nil {
			return err
		}
		if team != "" {
			if err := teams.LockTeam(ctx, tx, team); err != nil {
				return err
			}
			inviter, err := personTx(ctx, tx, admin)
			if err != nil {
				return err
			}
			invitation, err := s.Teams.InviteByServerTx(ctx, tx, inviter, team, email, role)
			if errors.Is(err, teams.ErrNotFound) {
				return ErrTeamNotFound
			}
			if err != nil {
				return err
			}
			// Without mail too, the address counts as confirmed: the server's admin typed it. A team's own admin has no such word.
			if _, err = tx.Exec(ctx, `UPDATE sign_in_links SET mailed=true WHERE kind=$1 AND invitation_id=$2`, signinlinks.Invitation, invitation.InvitationID); err != nil {
				return err
			}
			out.URL, out.ExpiresAt = invitation.URL, invitation.ExpiresAt
			return adminEventTx(ctx, tx, admin, "user.invited", "team", team)
		}
		if role != "" {
			return ErrInvalid
		}
		canonical, err := emailpolicy.Normalize(ctx, tx, email)
		if err != nil {
			return err
		}
		var taken bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE status<>'waiting' AND (canonical_email=$1 OR paperboat.canonical_email_address(primary_email)=$1))`, canonical).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrAccountExists
		}
		token, err := signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Invitation, Email: email, Mailed: true, CreatedBy: admin, ExpiresAt: out.ExpiresAt})
		if err != nil {
			return err
		}
		address := signinlinks.URL(s.ConsoleOrigin, token)
		if out.Mailed {
			err = s.mailTx(ctx, tx, canonicalInput(email), serverInvitationMail(address, out.ExpiresAt))
		} else {
			out.URL = address
		}
		if err != nil {
			return err
		}
		return adminEventTx(ctx, tx, admin, "user.invited", "sign_in", "sign-in")
	})
	return out, err
}

// personTx is the account of an admin: the inviter of a team is a person.
func personTx(ctx context.Context, tx *db.Tx, admin string) (userID string, err error) {
	err = tx.QueryRow(ctx, `SELECT user_id FROM operator_accounts WHERE id=$1 AND user_id IS NOT NULL`, admin).Scan(&userID)
	return userID, err
}

// RevokeInvitation takes back one of signinlinks.OpenInvitations: its link opens nothing from now on. ErrInvitationClosed when
// it was accepted, revoked or expired meanwhile.
func (s *Service) RevokeInvitation(ctx context.Context, admin, id string) error {
	return s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var team string
		err := tx.QueryRow(ctx, `SELECT team_id FROM `+signinlinks.OpenInvitations+` o WHERE id=$1`, id).Scan(&team)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvitationClosed
		}
		if err != nil {
			return err
		}
		if team == "" {
			tag, err := tx.Exec(ctx, `DELETE FROM sign_in_links WHERE kind=$1 AND invitation_id IS NULL AND `+signinlinks.PublicID+`=$2`, signinlinks.Invitation, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrInvitationClosed // accepted a moment ago
			}
			return adminEventTx(ctx, tx, admin, "user.invitation_revoked", "sign_in", "sign-in")
		}
		if err = teams.LockTeam(ctx, tx, team); err != nil {
			return err
		}
		person, err := personTx(ctx, tx, admin)
		if err != nil {
			return err
		}
		if err = teams.CancelByServerTx(ctx, tx, person, team, id); errors.Is(err, teams.ErrExpired) {
			return ErrInvitationClosed
		}
		if err != nil {
			return err
		}
		return adminEventTx(ctx, tx, admin, "user.invitation_revoked", "team", team)
	})
}

// ResetLink makes a link for a new password. Only an admin makes one for somebody who has a role in the admin panel: whoever
// has the link can take the account.
func (s *Service) ResetLink(ctx context.Context, operator, role, userID string) (Handover, error) {
	var out Handover
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var found, staff bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN user_credentials c ON c.user_id=u.id WHERE u.id=$1 AND u.status='active'),EXISTS(SELECT 1 FROM operator_accounts WHERE user_id=$1)`, userID).Scan(&found, &staff); err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if staff && role != "admin" {
			return ErrForbidden
		}
		var err error
		if out.URL, out.ExpiresAt, err = s.resetLinkTx(ctx, tx, userID, operator); err != nil {
			return err
		}
		out.Mailed = out.URL == ""
		return adminEventTx(ctx, tx, operator, "user.reset_link_created", "account", userID)
	})
	return out, err
}

// ConfirmAddress notes, on the admin's word, that an account's address is its owner's: without a mail server nothing else can.
// Their sign-ins stay, unlike after a mailed link, because the admin vouches for the person who has the account now.
func (s *Service) ConfirmAddress(ctx context.Context, admin, userID string) error {
	return s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := auth.ConfirmAddressTx(ctx, tx, userID); err != nil {
			return err
		}
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN user_credentials c ON c.user_id=u.id WHERE u.id=$1 AND u.status='active')`, userID).Scan(&found); err != nil {
			return err
		}
		if !found {
			return ErrNotFound // rolls the change back
		}
		return adminEventTx(ctx, tx, admin, "user.address_confirmed", "account", userID)
	})
}

// MayCreateTeam applies the rule for who makes teams.
func (s *Service) MayCreateTeam(ctx context.Context, userID string) (bool, error) {
	rules, err := signinrules.Read(ctx, s.Store.Pool())
	if err != nil || rules.TeamCreation == signinrules.TeamsByEveryone {
		return err == nil, err
	}
	var admin bool
	err = s.Store.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.operator_accounts WHERE user_id=$1 AND role='admin' AND status='active')`, userID).Scan(&admin)
	return admin, err
}

// CreateTeam makes a team named name for owner. Its identifier follows from the name.
func (s *Service) CreateTeam(ctx context.Context, admin, owner, name, operation string) (string, error) {
	var found bool
	if err := s.Store.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$1 AND status='active')`, owner).Scan(&found); err != nil {
		return "", err
	}
	if !found {
		return "", ErrNotFound
	}
	team, err := s.Teams.Create(ctx, owner, teams.CreateRequest{OperationID: operation, TeamID: teamSlug(name), Name: strings.TrimSpace(name)})
	if err != nil {
		return "", err
	}
	return team.TeamID, s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return adminEventTx(ctx, tx, admin, "team.created_for", "team", team.TeamID, audit.Change{Field: "owner", After: owner})
	})
}

func teamSlug(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	slug := strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "" }), "-")
	return strings.Trim(slug[:min(len(slug), 40)], "-")
}
