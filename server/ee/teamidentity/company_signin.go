package teamidentity

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// Signing in to a team at its company. The provider's issuer and subject say who somebody is, for this team only. An address
// never opens an account: a team's admin can make their provider say any. A person without an account gets one, which this
// provider opens until they sign in to it on the usual page; everybody else signs in to their account first and connects it.
// For somebody new the provider has to vouch for the address, and the team's DNS record has to be there right then.

var (
	ErrNoDomainSignIn    = errors.New("no company sign-in for this domain")
	ErrNoAccess          = errors.New("you have no access to this team")
	ErrAccessOff         = errors.New("the company turned this person's access off")
	ErrWorkOnly          = errors.New("the team only allows work accounts")
	ErrNoEmail           = errors.New("the company did not confirm a work address")
	ErrNotCompanyAddress = errors.New("the address is not in one of the team's domains")
	ErrDomainLapsed      = errors.New("the DNS record of the team's domain is gone")
	ErrConnectedElse     = errors.New("this company account is connected to another account")
	ErrOtherCompanyUser  = errors.New("your account is connected to another company account")
)

// AccountFirstError says that the person has an account the company did not make. They sign in to it on the usual page, then to the
// company, which only connects it. Email is that account's address, when it is the one the company gave.
type AccountFirstError struct{ Email string }

func (e *AccountFirstError) Error() string { return auth.ErrCompanyAccountFirst.Error() }

const (
	purposeSignIn = "company"
	purposeTest   = "company_test"

	// AccountThis signs in to the team with the account the browser has open, AccountWork with the one of the work address.
	AccountThis = "this"
	AccountWork = "work"

	NextSignIn   = "sign_in"   // one button
	NextChoose   = "choose"    // this account, or a separate work account
	NextWorkOnly = "work_only" // the open account is private, and the team takes none
	NextNoAccess = "no_access"

	NextAccessOff = "access_off" // the company turned their access off
	// StateSignedIn and StateJoining are also what Entrance says after the way back, or when nothing is due.

	StateSignedIn = "signed_in"
	StateJoining  = "joining" // the seat is being bought
	StateTested   = "tested"
)

// companyAccountSQL: the address of the account u is in one of the domains of team $1.
const companyAccountSQL = `EXISTS(SELECT 1 FROM team_sso_domains d WHERE d.team_id=$1 AND d.domain=split_part(lower(u.primary_email),'@',2))`

// What a working company sign-in of team t is: its own provider, or an active SAML connection.
const (
	ownSignInSQL  = `EXISTS(SELECT 1 FROM team_oidc_providers p WHERE p.team_id=t.team_id AND p.live)`
	samlSignInSQL = `EXISTS(SELECT 1 FROM team_identity_state s, jsonb_array_elements(s.connections) c WHERE s.team_id=t.team_id AND c->>'state'='active')`
)

// Entrance is the team's sign-in page for one visitor.
type Entrance struct {
	TeamID string `json:"team_id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Next   string `json:"next"`
	// Email is the address of the account that is open in this browser.
	Email string `json:"email,omitempty"`
}

// entrance is what Entrance says, and what a sign-in is held to again when it begins.
func (s *Service) entrance(ctx context.Context, tx *db.Tx, team, user, invitation string) (Entrance, error) {
	out := Entrance{TeamID: team, Next: NextSignIn}
	var private, jit, own, saml bool
	err := tx.QueryRow(ctx, `SELECT coalesce(display_name,team_id),allow_private_accounts,sso_jit OR `+groupsMappedSQL+`,`+ownSignInSQL+`,`+samlSignInSQL+`
 FROM teams t WHERE team_id=$1 AND deleted_at IS NULL`, team).Scan(&out.Name, &private, &jit, &own, &saml)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !own && !saml {
		return Entrance{}, ErrNoCompanyProvider
	}
	if err != nil {
		return Entrance{}, err
	}
	if out.Kind = "saml"; own {
		out.Kind = "oidc"
	}
	if user == "" {
		return out, nil // who comes is known only after the company's page
	}
	var member, connected, work, invited, signedIn, joining, off, unwanted bool
	if err = tx.QueryRow(ctx, `SELECT u.primary_email,
 EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$1 AND m.account_id=u.id AND m.active),
 EXISTS(SELECT 1 FROM team_company_identities i JOIN team_oidc_providers p ON p.team_id=i.team_id AND p.live AND p.issuer=i.issuer WHERE i.team_id=$1 AND i.account_id=u.id),
 u.email_verified AND `+companyAccountSQL+`,
 EXISTS(SELECT 1 FROM team_invitations i WHERE i.team_id=$1 AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now()
  AND (i.invitation_id=$3 OR i.recipient_account=u.id OR u.email_verified AND paperboat.canonical_email_address(i.recipient_email)=paperboat.canonical_email_address(u.primary_email))),
 EXISTS(SELECT 1 FROM team_members m JOIN teams t USING(team_id) WHERE m.team_id=$1 AND m.account_id=u.id AND m.active AND m.sso_verified_at>now()-make_interval(secs=>coalesce(t.sso_session_seconds,$4))),
 EXISTS(SELECT 1 FROM team_jit_requests j WHERE j.team_id=$1 AND j.account_id=u.id),`+accessOffSQL("$1", "u.id", "''")+`,
 (SELECT `+notWantedSQL("u.id", "''")+` FROM teams t WHERE t.team_id=$1)
 FROM users u WHERE u.id=$2 AND u.status='active'`, team, user, invitation, int(s.cfg.SSOSessionDefault.Seconds())).Scan(&out.Email, &member, &connected, &work, &invited, &signedIn, &joining, &off, &unwanted); err != nil {
		return Entrance{}, err
	}
	switch {
	case signedIn:
		out.Next = StateSignedIn
	case !member && !invited && off:
		out.Next = NextAccessOff
	case !member && joining:
		out.Next = StateJoining
	case !member && !invited && (!jit || unwanted):
		out.Next = NextNoAccess
	case out.Kind == "saml", work, connected:
	case !private:
		out.Next = NextWorkOnly
	case !member:
		out.Next = NextChoose
	}
	return out, nil
}

// Entrance answers a visitor of the team's direct link; user is who is signed in in this browser, or empty.
func (s *Service) Entrance(ctx context.Context, team, user, invitation string) (out Entrance, err error) {
	if s.company == nil {
		return out, ErrNoCompanyProvider
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, err = s.entrance(ctx, tx, team, user, invitation)
		return err
	})
	return out, err
}

// TeamOfDomain is the team where somebody with a work address in the domain can sign in at the company now. Every other domain
// gets the same answer after the same one query, so that nobody learns which ones a team has proved. The team's own provider
// lets new people in only from a domain with the team's DNS record; SAML needs an organization to go to.
func (s *Service) TeamOfDomain(ctx context.Context, raw string) (string, error) {
	domain, err := workspacedomain.NormalizeHostname(raw)
	if err != nil {
		return "", ErrDomain
	}
	if s.company == nil {
		return "", ErrNoDomainSignIn
	}
	var team string
	err = s.db.Pool().QueryRow(ctx, `SELECT t.team_id FROM team_sso_domains d JOIN teams t ON t.team_id=d.team_id AND t.deleted_at IS NULL
 WHERE d.domain=$1 AND CASE WHEN `+ownSignInSQL+` THEN d.source='dns' ELSE `+samlSignInSQL+` AND coalesce(t.workos_organization_id,'')<>'' END`, domain).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNoDomainSignIn
	}
	return team, err
}

// StartCompanySignIn sends the browser to the company. user is who is signed in here, for AccountThis only.
func (s *Service) StartCompanySignIn(ctx context.Context, team, account, user, invitation string) (address, browser string, err error) {
	if s.company == nil {
		return "", "", ErrNoCompanyProvider
	}
	switch {
	case account == AccountWork:
		user = ""
	case account != AccountThis || user == "":
		return "", "", ErrInvalid
	}
	entrance, err := s.Entrance(ctx, team, user, invitation)
	if err != nil {
		return "", "", err
	}
	switch entrance.Next {
	case NextAccessOff:
		return "", "", ErrAccessOff
	case NextNoAccess:
		return "", "", ErrNoAccess
	case NextWorkOnly:
		return "", "", ErrWorkOnly
	}
	live, err := provider(ctx, s.db.Pool(), team, true)
	if err != nil {
		return "", "", err
	}
	if live == nil {
		return "", "", ErrNoCompanyProvider
	}
	registration, err := s.withGroups(ctx, *live, team, false)
	if err != nil {
		return "", "", err
	}
	address, browser, err = s.company.OIDC.Begin(ctx, s.db.Pool(), registration, oidclogin.Trip{TeamID: team, Purpose: purposeSignIn, UserID: user})
	s.signInBroken(ctx, team, err)
	return address, browser, err
}

// SAMLOrganization is where the hosted sign-in sends the people of a team that signs in with SAML, empty for any other team.
func (s *Service) SAMLOrganization(ctx context.Context, team string) (organization string, err error) {
	entrance, err := s.Entrance(ctx, team, "", "")
	if err != nil || entrance.Kind != "saml" {
		return "", err
	}
	err = s.db.Pool().QueryRow(ctx, `SELECT coalesce(workos_organization_id,'') FROM teams WHERE team_id=$1`, team).Scan(&organization)
	if err == nil && organization == "" {
		err = ErrNoCompanyProvider
	}
	return organization, err
}

// StartTest sends an admin to the provider to try the settings: the saved ones that wait, or the ones in use.
func (s *Service) StartTest(ctx context.Context, account, team string) (address, browser string, err error) {
	if s.company == nil {
		return "", "", ErrNotConfigured
	}
	var p *OIDCProvider
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		var proved bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_sso_domains WHERE team_id=$1 AND source='dns')`, team).Scan(&proved); err != nil {
			return err
		}
		if !proved {
			return ErrDomainMissing
		}
		p, err = s.tested(ctx, tx, team)
		return err
	})
	if err != nil {
		return "", "", err
	}
	registration, err := s.withGroups(ctx, *p, team, true)
	if err != nil {
		return "", "", err
	}
	return s.company.OIDC.Begin(ctx, s.db.Pool(), registration, oidclogin.Trip{TeamID: team, Purpose: purposeTest, UserID: account})
}

func (s *Service) tested(ctx context.Context, q queryRower, team string) (*OIDCProvider, error) {
	p, err := provider(ctx, q, team, false)
	if err == nil && p == nil {
		p, err = provider(ctx, q, team, true)
	}
	if err == nil && p == nil {
		err = ErrNoCompanyProvider
	}
	return p, err
}

// SignedIn is how a company sign-in ended. Session is set when the browser gets another account.
type SignedIn struct {
	State   string        `json:"state"`
	TeamID  string        `json:"team_id"`
	Session *auth.Session `json:"-"`
	// Groups are what the provider sent in a test sign-in; absent where it cannot send any.
	Groups *oidclogin.TestedGroups `json:"groups,omitempty"`
}

// FinishCompanySignIn takes the provider's answer. user is who is signed in in this browser, or empty: a trip that began with
// an account ends with that account only. A test that a setup link began (ctx, Setup.Context) ends with that link.
func (s *Service) FinishCompanySignIn(ctx context.Context, team, code, state, browser, user string) (SignedIn, error) {
	var email string
	var counts bool
	out, err := s.finishCompanySignIn(ctx, team, code, state, browser, user, &email, &counts)
	if counts {
		s.signInEnded(ctx, team, email, err)
	}
	return out, err
}

// finishCompanySignIn also says who it was, and whether it was a member's sign-in that came back to where it began.
func (s *Service) finishCompanySignIn(ctx context.Context, team, code, state, browser, user string, email *string, counts *bool) (SignedIn, error) {
	if s.company == nil {
		return SignedIn{}, ErrNoCompanyProvider
	}
	trip, err := oidclogin.Take(ctx, s.db.Pool(), oidclogin.Trip{TeamID: team}, state, browser)
	if err != nil {
		return SignedIn{}, err
	}
	if trip.UserID == "" || trip.UserID == user {
		ctx = audit.WithSetupLink(context.WithValue(ctx, setupKey{}, (*Setup)(nil)), "") // the person's own trip
	} else if setup := setupOf(ctx); setup == nil || trip.Purpose != purposeTest || setup.Team != team || setup.Maker != trip.UserID {
		return SignedIn{}, oidclogin.ErrExpired
	} else {
		ctx = setup.Context(ctx)
	}
	*counts = trip.Purpose != purposeTest
	var p *OIDCProvider
	if trip.Purpose == purposeTest {
		p, err = s.tested(ctx, s.db.Pool(), team)
	} else if p, err = provider(ctx, s.db.Pool(), team, true); err == nil && p == nil {
		err = ErrNoCompanyProvider
	}
	if err != nil {
		return SignedIn{}, err
	}
	registration, err := s.withGroups(ctx, *p, team, trip.Purpose == purposeTest)
	if err != nil {
		return SignedIn{}, err
	}
	person, err := s.company.OIDC.Finish(ctx, registration, trip, code)
	if err != nil {
		return SignedIn{}, err
	}
	*email = person.Email
	in := companySignIn{Service: s, team: team, user: trip.UserID, test: trip.Purpose == purposeTest, provider: *p, person: person}
	if err = in.vouched(ctx); err != nil {
		return SignedIn{}, err
	}
	return in.finish(ctx)
}

// companySignIn is one answer of a team's provider.
type companySignIn struct {
	*Service
	team, user string // user began it signed in, to keep that account
	test       bool
	provider   OIDCProvider
	person     oidclogin.Person
	// recordRead: the team's DNS record was there just now, so the address may find an account.
	recordRead bool
	// role is what the person's groups give in this team, or empty.
	role string
}

// accountName is the provider's name for the person, as long as names may be here.
func accountName(name string) string {
	runes := []rune(strings.Join(strings.FieldsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " "))
	return string(runes[:min(len(runes), 80)])
}

func domainOf(email string) string { return email[strings.LastIndexByte(email, '@')+1:] }

// vouched checks what the provider says about the address, and reads the DNS record when the person is new here, or may be
// after a test: another app at the provider that is in use connects everybody again.
func (in *companySignIn) vouched(ctx context.Context) error {
	p := in.person
	if at := strings.LastIndexByte(p.Email, '@'); at < 1 || at == len(p.Email)-1 {
		return ErrNoEmail
	}
	// Microsoft says nothing about addresses. The team's own directory (one tenant, never everybody's) gave this one.
	if !p.EmailVerified && (p.EmailVerifiedSaid || in.provider.Kind != KindMicrosoft) {
		return ErrNoEmail
	}
	proved := func(domain string) (ok bool, err error) {
		err = in.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_sso_domains WHERE team_id=$1 AND domain=$2 AND source='dns')`, in.team, domain).Scan(&ok)
		return ok, err
	}
	ok, err := proved(domainOf(p.Email))
	if err == nil && ok && in.provider.Kind == KindGoogle { // everybody's Google accounts come from the same issuer
		ok, err = proved(p.HostedDomain)
	}
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotCompanyAddress
	}
	var known bool
	if err = in.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE team_id=$1 AND issuer=$2 AND subject=$3)`, in.team, in.provider.Issuer, p.Subject).Scan(&known); err != nil || known && !in.test {
		return err
	}
	domain := domainOf(p.Email)
	mine, err := in.proof(ctx, in.team, domain)
	if err != nil {
		return err
	}
	found, err := in.records(ctx, domain)
	if err != nil {
		return err
	}
	if !slices.Contains(found, mine) {
		return ErrDomainLapsed
	}
	in.recordRead = true
	return nil
}

func (in *companySignIn) finish(ctx context.Context) (SignedIn, error) {
	out := SignedIn{TeamID: in.team}
	var join *joinRequest
	var gone bool
	err := teams.MembershipTx(ctx, in.db, func(ctx context.Context, tx *db.Tx) error {
		out.State, out.Session, join, gone = StateSignedIn, nil, nil, false
		if err := teams.LockTeam(ctx, tx, in.team); err != nil {
			return err
		}
		if in.test {
			out.State = StateTested
			err := in.promoteTx(ctx, tx)
			if err == nil {
				out.Groups, err = in.testedGroupsTx(ctx, tx)
			}
			return err
		}
		// The provider may have been changed while the person was there.
		now, err := provider(ctx, tx, in.team, true)
		if err != nil {
			return err
		}
		if now == nil || now.Issuer != in.provider.Issuer || now.ClientID != in.provider.ClientID {
			return oidclogin.ErrExpired
		}
		if err = in.groupRoleTx(ctx, tx); err != nil {
			return err
		}
		account, err := in.accountTx(ctx, tx)
		if err != nil {
			return err
		}
		if gone, err = in.followGroupsTx(ctx, tx, account); err != nil || gone {
			return err // out of the team is kept, and there is no session
		}
		if join, err = in.enterTx(ctx, tx, account); err != nil {
			return err
		}
		if join != nil {
			out.State = StateJoining
		}
		if err = in.groupsChangedTx(ctx, tx, in.team); err != nil {
			return err
		}
		if in.user == "" {
			session, err := in.company.Auth.CreateCompanySessionTx(ctx, tx, account, in.team, in.person.Session)
			if err != nil {
				return err
			}
			out.Session = &session
		}
		return nil
	})
	if err == nil && gone {
		err = ErrNoAccess
	}
	if err != nil {
		return SignedIn{}, err
	}
	if join != nil {
		// The seat is bought outside the transaction. The worker tries again when this fails.
		joinCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := in.join(joinCtx, *join); errors.Is(err, ErrAccessOff) || errors.Is(err, ErrNoAccess) {
			return SignedIn{}, err // it ended in this moment
		} else if err != nil {
			slog.WarnContext(ctx, "a company sign-in did not join its team yet; the worker tries again", "team", in.team, "error", err)
		} else {
			out.State = StateSignedIn
		}
	}
	return out, nil
}

// promoteTx makes the tested settings the ones members use.
func (in *companySignIn) promoteTx(ctx context.Context, tx *db.Tx) error {
	t, _, err := authorizeTx(ctx, tx, in.user, in.team, true)
	if err != nil {
		return err
	}
	if !t.paid {
		return ErrNeedsPlan
	}
	saml, err := samlActiveTx(ctx, tx, in.team)
	if err != nil {
		return err
	}
	if saml {
		return ErrSAMLActive
	}
	waiting, err := provider(ctx, tx, in.team, false)
	if err != nil {
		return err
	}
	before, err := provider(ctx, tx, in.team, true)
	if err != nil {
		return err
	}
	now := waiting
	if now == nil {
		now = before // the settings in use were tried again
	}
	if now == nil || !now.ChangedAt.Equal(in.provider.ChangedAt) {
		return oidclogin.ErrExpired // other settings than the ones that were tried
	}
	if waiting == nil {
		return in.countTestTx(ctx, tx)
	}
	if err = onlyMissingTx(ctx, tx, in.team, signInUsedSQL); err != nil {
		return err
	}
	if err = mayReplaceTx(ctx, tx, t, in.team, waiting.Issuer, waiting.ClientID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM team_oidc_providers WHERE team_id=$1 AND live`, in.team); err != nil {
		return err
	}
	if before != nil && (before.Issuer != waiting.Issuer || before.ClientID != waiting.ClientID) {
		// Another provider, or another app at the same one with its own subjects: everybody connects again.
		if _, err = tx.Exec(ctx, `DELETE FROM team_company_identities WHERE team_id=$1`, in.team); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM team_jit_requests WHERE team_id=$1`, in.team); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE team_oidc_providers SET live=true,setup_link=NULL WHERE team_id=$1`, in.team); err != nil {
		return err
	}
	if err = teams.AuditDirectoryChangeTx(ctx, tx, in.user, in.team, "sso.provider_live", map[string]any{"provider": waiting.Kind, "issuer": waiting.Issuer}); err != nil {
		return err
	}
	if before == nil || before.Issuer != waiting.Issuer || before.ClientID != waiting.ClientID {
		what := "set up"
		if before != nil {
			what = "changed"
		}
		if err = in.noticeTx(ctx, tx, in.user, in.team, noticeSignIn, what); err != nil {
			return err
		}
	}
	if err = in.groupsChangedTx(ctx, tx, in.team); err != nil {
		return err
	}
	return in.countTestTx(ctx, tx)
}

// countTestTx lets the admin's test count as their own sign-in where their account has the work address, so that Require SSO
// does not lock them out. Any other account is only connected by the person's own choice.
func (in *companySignIn) countTestTx(ctx context.Context, tx *db.Tx) error {
	if setupOf(ctx) != nil {
		return nil // somebody else tested, whatever address their provider says
	}
	var own bool
	if err := tx.QueryRow(ctx, `SELECT email_verified AND lower(primary_email)=$2 FROM users WHERE id=$1`, in.user, in.person.Email).Scan(&own); err != nil || !own {
		return err
	}
	account, err := in.accountTx(ctx, tx)
	if errors.Is(err, ErrConnectedElse) || errors.Is(err, ErrOtherCompanyUser) {
		return nil // the test went through all the same
	}
	if err != nil {
		return err
	}
	if in.provider.Kind != KindGoogle && in.person.Groups.Problem == "" { // a test always asks for them
		if err = in.keepGroupsTx(ctx, tx); err != nil {
			return err
		}
	}
	if _, err = in.enterTx(ctx, tx, account); err != nil {
		return err
	}
	return in.groupsChangedTx(ctx, tx, in.team)
}

// accountTx finds the person's account, or makes it, and connects it to the company account for this team.
func (in *companySignIn) accountTx(ctx context.Context, tx *db.Tx) (string, error) {
	var account, address string
	var made bool
	err := tx.QueryRow(ctx, `SELECT i.account_id,i.work AND u.made_by_company IS NOT DISTINCT FROM $1,lower(u.primary_email) FROM team_company_identities i JOIN users u ON u.id=i.account_id WHERE i.team_id=$1 AND i.issuer=$2 AND i.subject=$3`,
		in.team, in.provider.Issuer, in.person.Subject).Scan(&account, &made, &address)
	if err == nil {
		switch {
		case in.user != "" && in.user != account:
			return "", ErrConnectedElse
		case in.user == "" && !made:
			if address != in.person.Email {
				address = ""
			}
			return "", &AccountFirstError{Email: address}
		}
		if in.user == "" {
			// The company opens an account only as long as the account's address is the company's.
			if err = in.companyAddressTx(ctx, tx, address); err != nil {
				return "", err
			}
			if err = in.company.Auth.MaySignInTx(ctx, tx, account); err != nil {
				return "", err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE team_company_identities SET signed_in_at=now(),email=$4 WHERE team_id=$1 AND issuer=$2 AND subject=$3`, in.team, in.provider.Issuer, in.person.Subject, in.person.Email)
		return account, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if !in.recordRead {
		return "", oidclogin.ErrExpired // disconnected between the two reads
	}
	if account, made, err = in.newAccountTx(ctx, tx); err != nil {
		return "", err
	}
	var other bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_company_identities WHERE team_id=$1 AND account_id=$2 AND issuer=$3)`, in.team, account, in.provider.Issuer).Scan(&other); err != nil {
		return "", err
	}
	if other {
		return "", ErrOtherCompanyUser
	}
	// One that is left is of a provider the team had before.
	if _, err = tx.Exec(ctx, `DELETE FROM team_company_identities WHERE team_id=$1 AND account_id=$2`, in.team, account); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO team_company_identities(team_id,issuer,subject,account_id,email,work) VALUES($1,$2,$3,$4,$5,$6)`, in.team, in.provider.Issuer, in.person.Subject, account, in.person.Email, made); err != nil {
		return "", err
	}
	var private bool
	if err = tx.QueryRow(ctx, `SELECT NOT `+companyAccountSQL+` FROM users u WHERE u.id=$2`, in.team, account).Scan(&private); err != nil {
		return "", err
	}
	return account, teams.AuditDirectoryChangeTx(ctx, tx, account, in.team, "sso.account_connected", map[string]any{"private": private})
}

func (in *companySignIn) companyAddressTx(ctx context.Context, tx *db.Tx, address string) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_sso_domains WHERE team_id=$1 AND domain=$2 AND source='dns')`, in.team, domainOf(address)).Scan(&ok)
	if err == nil && !ok {
		err = ErrNotCompanyAddress
	}
	return err
}

// newAccountTx is the account for a company account that is new in this team: the one that is open in the browser, or a new
// one (made), never one the address finds.
func (in *companySignIn) newAccountTx(ctx context.Context, tx *db.Tx) (account string, made bool, err error) {
	if err = in.companyAddressTx(ctx, tx, in.person.Email); err != nil { // the domain may have gone meanwhile
		return "", false, err
	}
	if in.user != "" {
		var work, allowed, unclaimed bool
		var address string
		if err = tx.QueryRow(ctx, `SELECT u.email_verified AND lower(u.primary_email)=$3,t.allow_private_accounts OR u.email_verified AND `+companyAccountSQL+`,u.made_by_company IS NOT NULL,u.primary_email
 FROM users u, teams t WHERE u.id=$2 AND u.status='active' AND t.team_id=$1`, in.team, in.user, in.person.Email).Scan(&work, &allowed, &unclaimed, &address); err != nil {
			return "", false, err
		}
		if unclaimed { // the company that made it opens it, and would come into this team with it
			return "", false, &AccountFirstError{Email: address}
		}
		if !work && !allowed {
			return "", false, ErrWorkOnly
		}
		return in.user, false, nil
	}
	var taken bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE lower(primary_email)=$1 AND status<>'deleted')`, in.person.Email).Scan(&taken); err != nil {
		return "", false, err
	}
	if taken {
		return "", false, &AccountFirstError{Email: in.person.Email}
	}
	// Nobody gets an account who may not enter the team.
	if _, may, err := in.invitedTx(ctx, tx, ""); err != nil {
		return "", false, err
	} else if !may {
		return "", false, ErrNoAccess
	}
	// The mailbox is not proved: what waits elsewhere for this address stays closed until its person signs in on the usual page.
	if account, _, err = auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: in.person.Email, Name: accountName(in.person.Name), Invited: true, Method: "company"}); err != nil {
		return "", false, err
	}
	_, err = tx.Exec(ctx, `UPDATE users SET made_by_company=$2 WHERE id=$1`, account, in.team)
	return account, true, err
}

// invitedTx says whether the person is a member, and whether an invitation or the team's rule lets them in. Whom the company
// turned off over SCIM only an invitation lets in, which an admin of the team wrote after all.
func (in *companySignIn) invitedTx(ctx context.Context, tx *db.Tx, account string) (member, may bool, err error) {
	var everybody, invited, off bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_members WHERE team_id=$1 AND account_id=$2 AND active),
 t.sso_jit AND NOT `+notWantedSQL("$2", "$3")+`,EXISTS(SELECT 1 FROM team_invitations i WHERE `+teams.CompanyInvitationSQL+`),`+accessOffSQL("$1", "$2", "$3")+`
 FROM teams t WHERE t.team_id=$1 AND t.deleted_at IS NULL`, in.team, account, in.person.Email).Scan(&member, &everybody, &invited, &off)
	if err == nil && off && !member && !invited {
		err = ErrAccessOff
	}
	return member, everybody || invited || in.role != "", err
}

// enterTx counts the sign-in for a member, and lets somebody in who may join: by an invitation to the work address or the
// account, or because the team takes everybody from the company, whose seat is then bought (join).
func (in *companySignIn) enterTx(ctx context.Context, tx *db.Tx, account string) (*joinRequest, error) {
	member, may, err := in.invitedTx(ctx, tx, account)
	if err != nil {
		return nil, err
	}
	if !member && !may {
		return nil, ErrNoAccess
	}
	if !member {
		joined, err := teams.AcceptCompanyInvitationTx(ctx, tx, account, in.team, in.person.Email)
		if err != nil {
			return nil, err
		}
		if !joined {
			r := joinRequest{team: in.team, account: account}
			if _, err = tx.Exec(ctx, `INSERT INTO team_jit_requests(team_id,account_id,sso_session) VALUES($1,$2,$3) ON CONFLICT(team_id,account_id) DO UPDATE SET signed_in_at=now(),sso_session=EXCLUDED.sso_session`, in.team, account, in.person.Session); err != nil {
				return nil, err
			}
			return &r, tx.QueryRow(ctx, `SELECT owner_account FROM teams WHERE team_id=$1`, in.team).Scan(&r.owner)
		}
	}
	if _, err = tx.Exec(ctx, `SELECT record_company_signin($1,$2)`, in.team, account); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `UPDATE team_members SET sso_session=$3 WHERE team_id=$1 AND account_id=$2 AND sso_session IS DISTINCT FROM $3`, in.team, account, in.person.Session); err != nil {
		return nil, err
	}
	return nil, teams.AuditDirectoryChangeTx(ctx, tx, account, in.team, "sso.signed_in", nil)
}
