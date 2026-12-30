package signin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// Signing in with an OIDC provider (package oidclogin). A person is known by the provider's own subject, never by their address.

// The purposes of a trip to a provider.
const (
	PurposeSignIn     = "sign_in"
	PurposeConnect    = "connect"
	PurposeAdminPanel = "admin_panel"
	purposeTest       = "test"
)

type provider struct {
	id, name, issuer, clientID          string
	enabled, registrations, trustsEmail bool
	secret                              []byte
	mapped                              bool // its groups give teams
	groupsProblem                       string
	groupsTestedAt                      *time.Time
	groupsTested                        []string
}

const providerColumns = `id,name,issuer,client_id,coalesce(client_secret_cipher,''::bytea),enabled,registrations,trusts_email,
 EXISTS(SELECT 1 FROM paperboat.sign_in_provider_groups g WHERE g.provider_id=sign_in_providers.id),coalesce(groups_problem,''),groups_tested_at,groups_tested`

func scanProvider(row pgx.Row) (p provider, err error) {
	err = row.Scan(&p.id, &p.name, &p.issuer, &p.clientID, &p.secret, &p.enabled, &p.registrations, &p.trustsEmail, &p.mapped, &p.groupsProblem, &p.groupsTestedAt, &p.groupsTested)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return p, err
}

// ProviderClient reaches providers. A provider on a private address is fine: on a self-hosted server it often stands next to
// it, and only an admin adds one.
func ProviderClient() *http.Client {
	//paperboat:allow-source-policy default-http owner=signin reason=bounded_reply_timeout_and_no_redirects
	return oidclogin.HTTPClient(http.DefaultTransport)
}

// providerError gives a refusal of package oidclogin this package's code.
func providerError(err error) error {
	for from, to := range map[error]Error{oidclogin.ErrUnreachable: ErrProviderUnreachable, oidclogin.ErrRefused: ErrProviderRefused} {
		if errors.Is(err, from) {
			return fmt.Errorf("%w: %w", to, err)
		}
	}
	if errors.Is(err, oidclogin.ErrExpired) {
		return ErrExpired
	}
	return err
}

// callbackURL is one of two addresses: the console's or the admin panel's.
func (s *Service) callbackURL(id, purpose string) string {
	origin := s.ConsoleOrigin
	if purpose == PurposeAdminPanel || purpose == purposeTest {
		origin = s.AdminOrigin
	}
	return strings.TrimRight(origin, "/") + "/login/provider/" + id
}

func (s *Service) client(p provider, purpose string) oidclogin.Provider {
	return oidclogin.Provider{Issuer: p.issuer, ClientID: p.clientID, Secret: p.secret, RedirectURL: s.callbackURL(p.id, purpose), Groups: p.mapped || purpose == purposeTest}
}

// StartProvider begins a trip: the provider's page to open, and the cookie that binds the way back to this browser. userID is
// who connects the provider.
func (s *Service) StartProvider(ctx context.Context, id, purpose, userID string) (address, browser string, err error) {
	if purpose != PurposeSignIn && purpose != PurposeAdminPanel && (purpose != PurposeConnect || userID == "") {
		return "", "", ErrInvalid
	}
	if purpose == PurposeSignIn {
		if err = signinrules.CheckAddress(ctx, s.Store.Pool()); err != nil {
			return "", "", err
		}
	}
	p, err := scanProvider(s.Store.Pool().QueryRow(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers WHERE id=$1 AND enabled`, id))
	if err != nil {
		return "", "", err
	}
	address, browser, err = s.OIDC.Begin(ctx, s.Store.Pool(), s.client(p, purpose), oidclogin.Trip{ProviderID: id, Purpose: purpose, UserID: userID})
	return address, browser, providerError(err)
}

// person is what a provider says about who signed in.
type person struct {
	identity
	name string
	// confirmed: the provider says so, or the admin trusts its addresses and it does not say otherwise.
	confirmed bool
	groups    oidclogin.Groups
	asked     bool // for the groups
}

// ask reads who came back.
func (s *Service) ask(ctx context.Context, p provider, t oidclogin.Trip, code string) (person, error) {
	who, err := s.OIDC.Finish(ctx, s.client(p, t.Purpose), t, code)
	if err != nil {
		return person{}, providerError(err)
	}
	out := person{identity: identity{provider: p.id, subject: who.Subject, email: who.Email}, confirmed: who.EmailVerified || p.trustsEmail && !who.EmailVerifiedSaid, groups: who.Groups, asked: p.mapped}
	if out.name, err = cleanName(who.Name); err != nil {
		out.name, _ = cleanName(who.Username)
	}
	return out, nil
}

// FinishProvider ends the trip. userID is who is signed in on this browser, for connecting a provider.
func (s *Service) FinishProvider(ctx context.Context, id, code, state, browser, userID string) (Outcome, error) {
	t, err := oidclogin.Take(ctx, s.Store.Pool(), oidclogin.Trip{ProviderID: id}, state, browser)
	if err != nil {
		return Outcome{}, providerError(err)
	}
	if t.Purpose == PurposeConnect && (userID == "" || t.UserID != userID) {
		return Outcome{}, ErrExpired
	}
	p, err := scanProvider(s.Store.Pool().QueryRow(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers WHERE id=$1 AND (enabled OR $2)`, id, t.Purpose == purposeTest))
	if err != nil {
		return Outcome{}, err
	}
	who, err := s.ask(ctx, p, t, code)
	if err != nil {
		return Outcome{}, err
	}
	if t.Purpose == purposeTest {
		return s.finishTest(ctx, p, who)
	}
	var out Outcome
	err = s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = Outcome{}
		// An admin may have switched it off, or pointed it elsewhere, while it was asked.
		now, err := scanProvider(tx.QueryRow(ctx, `SELECT `+providerColumns+` FROM sign_in_providers WHERE id=$1 AND enabled`, id))
		if err != nil {
			return err
		}
		if now.issuer != p.issuer || now.clientID != p.clientID {
			return ErrExpired
		}
		var known string
		err = tx.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE provider=$1 AND provider_subject=$2`, who.identity.name(), who.subject).Scan(&known)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		switch {
		case t.Purpose == PurposeConnect:
			out = Outcome{State: StateSignedIn}
			if err = s.connectTx(ctx, tx, userID, who.identity); err != nil {
				return err
			}
			return s.groupsTx(ctx, tx, now, userID, who)
		case t.Purpose == PurposeAdminPanel:
			out, err = s.providerAdminTx(ctx, tx, known)
			return err
		case known != "":
			if err = s.groupsTx(ctx, tx, now, known, who); err != nil {
				return err
			}
			out, err = s.beginTx(ctx, tx, known, id)
			return err
		}
		out, err = s.newAtProviderTx(ctx, tx, now, who)
		return err
	})
	return out, err
}

func (s *Service) providerAdminTx(ctx context.Context, tx *db.Tx, userID string) (Outcome, error) {
	if userID == "" {
		return Outcome{}, ErrForbidden
	}
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return Outcome{}, err
	}
	if !rules.AdminFrom(audit.ClientFrom(ctx).IP) {
		return Outcome{}, signinrules.ErrAddress
	}
	operatorID, _, err := operatorauth.AccountOperatorTx(ctx, tx, userID)
	if errors.Is(err, operatorauth.ErrNotFound) {
		return Outcome{}, ErrForbidden
	}
	if err != nil {
		return Outcome{}, err
	}
	return s.beginAdminTx(ctx, tx, operatorID, false)
}

// newAtProviderTx is a first sign-in through a provider, with an address that the provider or the admin vouches for: the account with this address when both sides confirm it and the
// admin trusts the provider, or a new account. Any other account with it stays as it is (ErrEmailTaken): the person signs in and connects the provider.
func (s *Service) newAtProviderTx(ctx context.Context, tx *db.Tx, p provider, who person) (out Outcome, err error) {
	if who.email == "" {
		return Outcome{}, fmt.Errorf("%w: it gives no e-mail address", ErrProviderRefused)
	}
	// Before anything is looked up, so that the answer does not tell whether the address has an account.
	if !who.confirmed {
		return Outcome{}, ErrEmailUnconfirmed
	}
	var userID, address string
	var confirmed, connected bool
	err = tx.QueryRow(ctx, `SELECT u.id,lower(u.primary_email),u.email_verified,EXISTS(SELECT 1 FROM user_identities i WHERE i.user_id=u.id AND i.provider=$2)
 FROM users u WHERE paperboat.canonical_email_address(u.primary_email)=paperboat.canonical_email_address($1)`, who.email, who.identity.name()).Scan(&userID, &address, &confirmed, &connected)
	if err == nil {
		if p.trustsEmail && confirmed && address == who.email && !connected {
			if err = s.connectTx(ctx, tx, userID, who.identity); err != nil {
				return Outcome{}, err
			}
			if err = s.groupsTx(ctx, tx, p, userID, who); err != nil {
				return Outcome{}, err
			}
			return s.beginTx(ctx, tx, userID, p.id)
		}
		if err = s.Auth.MaySignInTx(ctx, tx, userID); err != nil {
			return Outcome{}, err
		}
		return Outcome{}, ErrEmailTaken
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, err
	}
	var invited bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_invitations i JOIN teams t USING(team_id) WHERE paperboat.canonical_email_address(i.recipient_email)=paperboat.canonical_email_address($1)
  AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now() AND t.deleted_at IS NULL AND NOT t.suspended)
 OR EXISTS(SELECT 1 FROM sign_in_links WHERE kind='invitation' AND invitation_id IS NULL AND email=$1 AND expires_at>now())`, who.email).Scan(&invited); err != nil {
		return Outcome{}, err
	}
	if !invited {
		grouped, err := groupLetsInTx(ctx, tx, p, who)
		if err != nil {
			return Outcome{}, err
		}
		if !grouped && !p.registrations {
			return Outcome{}, auth.ErrRegistrationsOff
		}
		if grouped { // like an invitation, unless they could register anyway and so join the team for new people too
			rules, err := signinrules.Read(ctx, tx)
			if err != nil {
				return Outcome{}, err
			}
			invited = !p.registrations || auth.MayRegister(rules, who.email, true, audit.ClientFrom(ctx).IP) != nil
		}
	}
	if err = signinrules.CheckAddress(ctx, tx); err != nil {
		return Outcome{}, err
	}
	if who.name == "" {
		who.name, _, _ = strings.Cut(who.email, "@")
	}
	userID, joined, err := auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: who.email, Name: who.name, Proven: true, Invited: invited, Method: p.id})
	if err != nil {
		return Outcome{}, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM sign_in_links WHERE kind='invitation' AND invitation_id IS NULL AND email=$1`, who.email); err != nil {
		return Outcome{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$3,$4)`, userID, who.identity.name(), who.subject, who.email); err != nil {
		return Outcome{}, err
	}
	if err = s.groupsTx(ctx, tx, p, userID, who); err != nil {
		return Outcome{}, err
	}
	out, err = s.beginTx(ctx, tx, userID, p.id)
	out.JoinedTeam = joined
	return out, err
}

// connectTx lets the person sign in with this provider account from now on. One account at a provider belongs to one
// person; connecting another one of the same provider replaces the first.
func (s *Service) connectTx(ctx context.Context, tx *db.Tx, userID string, i identity) error {
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM sign_in_providers WHERE id=$1 AND enabled`, i.provider).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_identities WHERE user_id=$1 AND provider=$2`, userID, i.name()); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$3,$4) ON CONFLICT (provider,provider_subject) DO NOTHING`, userID, i.name(), i.subject, i.email)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrProviderInUse
	}
	if err = s.eventTx(ctx, tx, userID, "user.provider_connected", map[string]any{"provider": name}); err != nil {
		return err
	}
	return s.NoticeTx(ctx, tx, userID, "A new way to sign in was connected")
}
