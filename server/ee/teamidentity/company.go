package teamidentity

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// A team's company sign-in with its own OIDC provider, which this server runs itself: the domains the team proves by a DNS
// record, and the provider's settings, which members get only after a test sign-in went through (company_signin.go).

var (
	ErrNeedsPlan         = errors.New("this needs a paid Team plan")
	ErrDomain            = errors.New("this is not a company domain")
	ErrDomainTaken       = errors.New("another team has proved this domain")
	ErrDomainRecord      = errors.New("the DNS record was not found")
	ErrDomainLookup      = errors.New("the domain's name servers did not answer")
	ErrDomainMissing     = errors.New("prove a domain first")
	ErrSAMLActive        = errors.New("the team signs in with SAML; remove that connection first")
	ErrOIDCActive        = errors.New("the team signs in with OpenID Connect; remove that provider first")
	ErrStillRequired     = errors.New("Require SSO needs this; turn it off first")
	ErrOneReviewAtATime  = errors.New("change Require SSO and private accounts one after the other")
	ErrNoCompanyProvider = errors.New("the team has no company sign-in of its own")
)

const (
	KindOkta      = "okta"
	KindMicrosoft = "microsoft"
	KindGoogle    = "google"
	KindOther     = "other"

	// recordLabel is the name of the TXT record below the team's domain.
	recordLabel = "_paperboat-company."
	recordValue = "paperboat-company="
	maxDomains  = 20
)

// Company is what a team's own provider needs besides the database.
type Company struct {
	Auth          *auth.Service
	OIDC          *oidclogin.Client
	EncryptionKey string
	// ConsoleOrigin has the page the provider sends people back to.
	ConsoleOrigin string
	// PublicBaseURL is this API as providers reach it.
	PublicBaseURL string
	// AgentLifetime ends the authorization of an AI agent (config MCP.MaxAuthorizationAge).
	AgentLifetime time.Duration
	// Google and Microsoft are the issuers' addresses; Microsoft's without the tenant.
	Google, Microsoft string
	// TXT reads the TXT records of a name from the domain's own name servers.
	TXT func(ctx context.Context, name string) ([]string, error)
}

// ConfigureCompany turns on company sign-in with a team's own provider.
func (s *Service) ConfigureCompany(c Company) { s.company = &c }

// ConfigureAuth gives the service that makes accounts and sessions; it exists after this one.
func (s *Service) ConfigureAuth(a *auth.Service) {
	if s.company != nil {
		s.company.Auth = a
	}
}

// OIDCProvider is a team's provider as its admins see it: never the secret.
type OIDCProvider struct {
	Kind      string    `json:"kind"`
	Issuer    string    `json:"issuer"`
	ClientID  string    `json:"client_id"`
	ChangedAt time.Time `json:"changed_at"`

	secret []byte
}

func (p OIDCProvider) registration(callback string) oidclogin.Provider {
	return oidclogin.Provider{Issuer: p.Issuer, ClientID: p.ClientID, Secret: p.secret, RedirectURL: callback}
}

func (s *Service) signInURL(team string) string {
	return strings.TrimRight(s.company.ConsoleOrigin, "/") + "/login/team/" + url.PathEscape(team)
}

func (s *Service) callbackURL(team string) string { return s.signInURL(team) + "/callback" }

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// provider is the team's provider: the one members use (live), or the settings that wait for a test.
func provider(ctx context.Context, q queryRower, team string, live bool) (*OIDCProvider, error) {
	var p OIDCProvider
	err := q.QueryRow(ctx, `SELECT kind,issuer,client_id,client_secret_cipher,changed_at FROM paperboat.team_oidc_providers WHERE team_id=$1 AND live=$2
 AND (live OR setup_link IS NULL OR EXISTS(SELECT 1 FROM paperboat.team_setup_links l WHERE l.id=setup_link AND l.expires_at>now()))`, team, live).
		Scan(&p.Kind, &p.Issuer, &p.ClientID, &p.secret, &p.ChangedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func samlActiveTx(ctx context.Context, tx *db.Tx, team string) (active bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_identity_state s, jsonb_array_elements(s.connections) c WHERE s.team_id=$1 AND c->>'state'='active')`, team).Scan(&active)
	return active, err
}

// readCompanyTx adds the team's own provider and domains to out.
func (s *Service) readCompanyTx(ctx context.Context, tx *db.Tx, team string, out *Status) error {
	saml, err := samlActiveTx(ctx, tx, team)
	if err != nil {
		return err
	}
	if saml {
		out.SSO.Kind = "saml"
	}
	if s.company == nil {
		return nil
	}
	if out.SSO.OIDC, err = provider(ctx, tx, team, true); err != nil {
		return err
	}
	if out.SSO.OIDC != nil {
		out.SSO.Kind = "oidc"
	}
	if out.SSO.OIDCUntested, err = provider(ctx, tx, team, false); err != nil {
		return err
	}
	out.SSO.CallbackURL, out.SSO.SignInURL, out.SSO.SignOutURL = s.callbackURL(team), s.signInURL(team), s.signOutURL(team)
	rows, err := tx.Query(ctx, `SELECT p.domain,p.token,d.team_id IS NOT NULL FROM team_domain_proofs p
 LEFT JOIN team_sso_domains d ON d.domain=p.domain AND d.team_id=p.team_id AND d.source='dns' WHERE p.team_id=$1 ORDER BY p.domain`, team)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var token string
		var verified bool
		d := Domain{Source: "dns", State: "pending"}
		if err = rows.Scan(&d.Domain, &token, &verified); err != nil {
			return err
		}
		if verified {
			d.State = "verified"
		}
		d.RecordName, d.RecordValue = recordLabel+d.Domain, recordValue+token
		out.SSO.Domains = append(out.SSO.Domains, d)
	}
	return rows.Err()
}

// companyTx runs a change of the team's own provider or domains by one of its admins.
func (s *Service) companyTx(ctx context.Context, account, team string, change func(context.Context, *db.Tx, teamRow) error) (Status, error) {
	if s.company == nil {
		return Status{}, ErrNotConfigured
	}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err != nil {
			return err
		}
		return change(ctx, tx, t)
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

// AddDomain gives the team the DNS record that proves the domain. Several teams may ask; the record decides.
func (s *Service) AddDomain(ctx context.Context, account, team, raw string) (Status, error) {
	domain, err := workspacedomain.NormalizeHostname(raw)
	if err != nil || len(recordLabel+domain) > 253 {
		return Status{}, ErrDomain
	}
	return s.companyTx(ctx, account, team, func(ctx context.Context, tx *db.Tx, t teamRow) error {
		if !t.paid {
			return ErrNeedsPlan
		}
		if err := onlyMissingTx(ctx, tx, team, signInUsedSQL); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_domain_proofs WHERE team_id=$1 AND domain<>$2`, team, domain).Scan(&count); err != nil {
			return err
		}
		if count >= maxDomains {
			return ErrInvalid
		}
		tag, err := tx.Exec(ctx, `INSERT INTO team_domain_proofs(team_id,domain,token) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, team, domain, credentials.Token())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.domain_added", map[string]any{"domain": domain})
	})
}

// proof is the record that proves team's domain; ErrInvalid when the team did not add it.
func (s *Service) proof(ctx context.Context, team, domain string) (string, error) {
	var token string
	err := s.db.Pool().QueryRow(ctx, `SELECT token FROM paperboat.team_domain_proofs WHERE team_id=$1 AND domain=$2`, team, domain).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalid
	}
	return recordValue + token, err
}

func (s *Service) records(ctx context.Context, domain string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	found, err := s.company.TXT(ctx, recordLabel+domain)
	if err != nil {
		return nil, errors.Join(ErrDomainLookup, err)
	}
	return found, nil
}

// VerifyDomain reads the DNS record and gives the domain to the team. One domain has one team: another team keeps it as
// long as its own record is there.
func (s *Service) VerifyDomain(ctx context.Context, account, team, domain string) (Status, error) {
	if s.company == nil {
		return Status{}, ErrNotConfigured
	}
	// Who may not change the team gets no lookup.
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err == nil && !t.paid {
			err = ErrNeedsPlan
		}
		return err
	}); err != nil {
		return Status{}, err
	}
	domain = strings.ToLower(domain)
	mine, err := s.proof(ctx, team, domain)
	if err != nil {
		return Status{}, err
	}
	found, err := s.records(ctx, domain)
	if err != nil {
		return Status{}, err
	}
	if !slices.Contains(found, mine) {
		return Status{}, ErrDomainRecord
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil { // the domain may leave another team
			return err
		}
		if _, _, err := authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		if err := onlyMissingTx(ctx, tx, team, signInUsedSQL); err != nil {
			return err
		}
		var token string
		err := tx.QueryRow(ctx, `SELECT token FROM team_domain_proofs WHERE team_id=$1 AND domain=$2`, team, domain).Scan(&token)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && recordValue+token != mine {
			return ErrInvalid // removed meanwhile
		}
		if err != nil {
			return err
		}
		var holder, source, theirs string
		err = tx.QueryRow(ctx, `SELECT d.team_id,d.source,coalesce(p.token,'') FROM team_sso_domains d LEFT JOIN team_domain_proofs p ON p.team_id=d.team_id AND p.domain=d.domain WHERE d.domain=$1`, domain).Scan(&holder, &source, &theirs)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && holder != team {
			if source != "dns" || theirs == "" || slices.Contains(found, recordValue+theirs) {
				return ErrDomainTaken
			}
			if err = teams.AuditDirectoryChangeTx(ctx, tx, "", holder, "sso.domain_removed", map[string]any{"domain": domain, "reason": "the DNS record is gone and another team proved the domain"}); err != nil {
				return err
			}
		}
		if holder == team && source == "dns" {
			return nil
		}
		if _, err = tx.Exec(ctx, `INSERT INTO team_sso_domains(domain,team_id,source) VALUES($1,$2,'dns') ON CONFLICT(domain) DO UPDATE SET team_id=EXCLUDED.team_id,source='dns'`, domain, team); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.domain_verified", map[string]any{"domain": domain})
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

// RemoveDomain gives the domain up. The last one stays while the team requires its company sign-in.
func (s *Service) RemoveDomain(ctx context.Context, account, team, domain string) (Status, error) {
	domain = strings.ToLower(domain)
	return s.companyTx(ctx, account, team, func(ctx context.Context, tx *db.Tx, t teamRow) error {
		var last bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_sso_domains WHERE team_id=$1 AND domain=$2 AND source='dns')
 AND NOT EXISTS(SELECT 1 FROM team_sso_domains WHERE team_id=$1 AND domain<>$2 AND source='dns') AND EXISTS(SELECT 1 FROM team_oidc_providers WHERE team_id=$1 AND live)`, team, domain).Scan(&last); err != nil {
			return err
		}
		if last && t.required {
			return ErrStillRequired
		}
		tag, err := tx.Exec(ctx, `DELETE FROM team_domain_proofs WHERE team_id=$1 AND domain=$2`, team, domain)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrInvalid
		}
		if _, err = tx.Exec(ctx, `DELETE FROM team_sso_domains WHERE team_id=$1 AND domain=$2 AND source='dns'`, team, domain); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.domain_removed", map[string]any{"domain": domain})
	})
}

// OIDCSettings is what an admin copies from the provider. Address is Okta's domain, Microsoft's tenant id or the issuer of any
// other provider; Google has one address for everybody. Without a ClientSecret the saved one stays.
type OIDCSettings struct {
	Kind         string `json:"kind"`
	Address      string `json:"address"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

var tenantID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// microsoftPersonal is the tenant of everybody's private Microsoft accounts.
const microsoftPersonal = "9188040d-6c67-4c5b-b112-36a304b66dad"

// issuer is the provider's address and what kind it really is: Google's and Microsoft's own rules (company_signin.go) also hold
// for somebody who enters their address as another provider.
func (c Company) issuer(kind, address string) (string, string, error) {
	address = strings.TrimSpace(address)
	google, microsoft := strings.TrimRight(c.Google, "/"), strings.TrimRight(c.Microsoft, "/")
	lower := strings.ToLower(address)
	switch {
	case kind == KindGoogle, kind == KindOther && strings.TrimRight(lower, "/") == google:
		return KindGoogle, google, nil
	case kind == KindMicrosoft, kind == KindOther && (lower == microsoft || strings.HasPrefix(lower, microsoft+"/")):
		tenant := strings.TrimSuffix(strings.Trim(strings.TrimPrefix(lower, microsoft), "/"), "/v2.0")
		if !tenantID.MatchString(tenant) || tenant == microsoftPersonal {
			return "", "", oidclogin.ErrInvalid // "common" and the like let any company in
		}
		return KindMicrosoft, microsoft + "/" + tenant + "/v2.0", nil
	case kind == KindOkta:
		if !strings.Contains(address, "://") {
			address = "https://" + address
		}
		return KindOkta, strings.TrimRight(address, "/"), nil
	case kind == KindOther:
		return KindOther, address, nil // the end counts: some issuers have a slash there
	}
	return "", "", oidclogin.ErrInvalid
}

// SaveOIDC keeps the provider's settings until a test sign-in goes through; members keep signing in with the ones before.
func (s *Service) SaveOIDC(ctx context.Context, account, team string, in OIDCSettings) (Status, error) {
	if s.company == nil {
		return Status{}, ErrNotConfigured
	}
	kind, issuer, err := s.company.issuer(in.Kind, in.Address)
	if err != nil {
		return Status{}, err
	}
	in.ClientID, in.ClientSecret = strings.TrimSpace(in.ClientID), strings.TrimSpace(in.ClientSecret)
	if err = (oidclogin.Provider{Issuer: issuer, ClientID: in.ClientID}).Validate(); err != nil || len(in.ClientSecret) > 4096 {
		return Status{}, oidclogin.ErrInvalid
	}
	// Who may not change the team makes this server ask nobody.
	if err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err == nil && !t.paid {
			err = ErrNeedsPlan
		}
		return err
	}); err != nil {
		return Status{}, err
	}
	if err = s.company.OIDC.Check(ctx, issuer); err != nil {
		return Status{}, err
	}
	return s.companyTx(ctx, account, team, func(ctx context.Context, tx *db.Tx, t teamRow) error {
		if err := onlyMissingTx(ctx, tx, team, signInUsedSQL); err != nil {
			return err
		}
		if saml, err := samlActiveTx(ctx, tx, team); err != nil {
			return err
		} else if saml {
			return ErrSAMLActive
		}
		if err := mayReplaceTx(ctx, tx, t, team, issuer, in.ClientID); err != nil {
			return err
		}
		var secret []byte
		if in.ClientSecret != "" {
			if secret, err = secrets.Encrypt(s.company.EncryptionKey, in.ClientSecret); err != nil {
				return err
			}
		} else {
			// The saved secret goes only where it went before: to another address it would be given away.
			err := tx.QueryRow(ctx, `SELECT client_secret_cipher FROM team_oidc_providers WHERE team_id=$1 AND issuer=$2 AND client_id=$3 ORDER BY live LIMIT 1`, team, issuer, in.ClientID).Scan(&secret)
			if errors.Is(err, pgx.ErrNoRows) {
				return oidclogin.ErrInvalid
			}
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_oidc_providers(team_id,live,kind,issuer,client_id,client_secret_cipher,setup_link) VALUES($1,false,$2,$3,$4,$5,$6)
 ON CONFLICT(team_id,live) DO UPDATE SET kind=EXCLUDED.kind,issuer=EXCLUDED.issuer,client_id=EXCLUDED.client_id,client_secret_cipher=EXCLUDED.client_secret_cipher,changed_at=clock_timestamp(),setup_link=EXCLUDED.setup_link`,
			team, kind, issuer, in.ClientID, secret, setupLinkID(ctx)); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.provider_saved", map[string]any{"provider": kind, "issuer": issuer})
	})
}

// mayReplaceTx refuses another provider, or another registration at it, from an account that may not fill the mapped groups.
func mayReplaceTx(ctx context.Context, tx *db.Tx, t teamRow, team, issuer, client string) error {
	live, err := provider(ctx, tx, team, true)
	if err != nil || live != nil && live.Issuer == issuer && live.ClientID == client {
		return err
	}
	return mayFillGroupsTx(ctx, tx, t, team, false)
}

// RemoveOIDC removes the settings that wait for a test, or else the provider itself, which ends the company sign-in.
func (s *Service) RemoveOIDC(ctx context.Context, account, team string) (Status, error) {
	return s.companyTx(ctx, account, team, func(ctx context.Context, tx *db.Tx, t teamRow) error {
		tag, err := tx.Exec(ctx, `DELETE FROM team_oidc_providers WHERE team_id=$1 AND NOT live`, team)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		if t.required {
			return ErrStillRequired
		}
		tag, err = tx.Exec(ctx, `DELETE FROM team_oidc_providers WHERE team_id=$1`, team)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNoCompanyProvider
		}
		if _, err = tx.Exec(ctx, `DELETE FROM team_company_failures WHERE team_id=$1 AND source=$2`, team, logSignIn); err != nil {
			return err
		}
		// The next provider starts without the roles of this one's groups.
		if _, err = tx.Exec(ctx, `DELETE FROM team_directory_group_roles WHERE team_id=$1 AND NOT EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1)`, team); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM sign_in_provider_trips WHERE team_id=$1`, team); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM team_company_identities WHERE team_id=$1`, team); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM team_jit_requests WHERE team_id=$1`, team); err != nil {
			return err
		}
		if err = s.noticeTx(ctx, tx, account, team, noticeSignIn, "removed"); err != nil {
			return err
		}
		if err = s.groupsChangedTx(ctx, tx, team); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.provider_removed", nil)
	})
}

// The parts of a team that whoever controls the company's provider decides about, as noticeTx names them.
const (
	noticeSignIn    = "company sign-in"
	noticeDirectory = "directory sync"
)

var noticeDecides = map[string]string{noticeSignIn: "who signs in to the team", noticeDirectory: "who is in the team"}

// samlNoticeTx mails the owner and the admins when the SAML connection in use becomes another one; connections is what WorkOS
// has now, before the sync stores it. WorkOS does not say who changed it, only we know who went to its setup page.
func (s *Service) samlNoticeTx(ctx context.Context, tx *db.Tx, team string, connections []Connection) error {
	if s.company == nil {
		return nil
	}
	now := []string{}
	for _, c := range connections {
		if c.State == "active" {
			now = append(now, c.ID)
		}
	}
	var had, same bool
	var opened string
	var byLink bool
	if err := tx.QueryRow(ctx, `WITH before AS (SELECT c->>'id' AS id FROM team_identity_state s, jsonb_array_elements(s.connections) c WHERE s.team_id=$1 AND c->>'state'='active')
 SELECT EXISTS(SELECT 1 FROM before),
 NOT EXISTS(SELECT id FROM before EXCEPT SELECT unnest($2::text[])) AND NOT EXISTS(SELECT unnest($2::text[]) EXCEPT SELECT id FROM before),
 coalesce(o.actor_user_id,''),coalesce(starts_with(o.actor_token_id,$3),false) FROM (SELECT 1) one LEFT JOIN LATERAL (SELECT actor_user_id,actor_token_id FROM audit_events
  WHERE resource_type='team' AND resource_id=$1 AND event_type='sso.setup_opened' AND metadata->>'intent' IS DISTINCT FROM 'dsync' ORDER BY created_at DESC LIMIT 1) o ON true`, team, now, setupLinkPrefix).Scan(&had, &same, &opened, &byLink); err != nil || same {
		return err
	}
	what := "changed"
	if !had {
		what = "set up"
	} else if len(now) == 0 {
		what = "removed"
	}
	where := "It was done on the SAML setup page"
	if byLink {
		where += ", last opened with the setup link made by "
	} else if opened != "" {
		where += ", last opened by "
	}
	return s.mailNoticeTx(ctx, tx, opened, team, noticeSignIn, what, where)
}

// noticeTx mails the owner and the admins that actor set up, changed or removed the team's company sign-in or directory sync:
// whoever controls the provider decides who enters the team.
func (s *Service) noticeTx(ctx context.Context, tx *db.Tx, actor, team, part, what string) error {
	return s.mailNoticeTx(ctx, tx, actor, team, part, what, "")
}

// mailNoticeTx: setup, when not empty, says where it was done, up to the name of actor, who last opened that page, if anybody did.
func (s *Service) mailNoticeTx(ctx context.Context, tx *db.Tx, actor, team, part, what, setup string) error {
	var name, who, id string
	if err := tx.QueryRow(ctx, `SELECT coalesce(nullif(t.display_name,''),t.team_id),coalesce((SELECT coalesce(nullif(u.display_name,''),u.primary_email) FROM users u WHERE u.id=$2),''),gen_random_uuid()::text
 FROM teams t WHERE t.team_id=$1`, team, actor).Scan(&name, &who, &id); err != nil {
		return err
	}
	by := "By " + who
	if setupOf(ctx) != nil {
		by = "With the setup link made by " + who
	}
	if setup != "" {
		by = setup + who
	}
	rows, err := tx.Query(ctx, `SELECT u.primary_email FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.active AND (m.role='admin' OR m.account_id=t.owner_account)
 JOIN users u ON u.id=m.account_id WHERE t.team_id=$1 AND u.status='active' AND u.email_verified AND u.primary_email<>'' ORDER BY u.id=t.owner_account DESC,u.id LIMIT 64`, team)
	if err != nil {
		return err
	}
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	link := strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/team?team=" + url.QueryEscape(team) + "&tab=security"
	for i, address := range addresses {
		title := "The " + part + " of " + name + " was " + what
		if _, err = transactionalmail.EnqueueOnceTx(ctx, tx, strings.ReplaceAll(part, " ", "-")+":"+id+":"+strconv.Itoa(i), transactionalmail.Compose(s.mail, address, "Paperboat: "+title, transactionalmail.Content{
			Heading:    title,
			Paragraphs: []string{by + ". If you did not expect this, look at it now: the provider decides " + noticeDecides[part] + "."},
			Button:     &transactionalmail.Button{Label: "Open the team", URL: link},
			Why:        "You got this because you administer this team.",
		})); err != nil {
			return err
		}
	}
	return nil
}

// privateSQL: the account u connected by i has no address of the company's.
const privateSQL = `NOT i.work AND NOT ` + companyAccountSQL

// refusePrivateTx ends the private accounts of the team's company sign-in; reviewed: who that is was shown.
func refusePrivateTx(ctx context.Context, tx *db.Tx, team, confirm string) error {
	members, err := reviewMembersTx(ctx, tx, `SELECT m.account_id,u.primary_email FROM team_company_identities i JOIN team_members m ON m.team_id=i.team_id AND m.account_id=i.account_id AND m.active
 JOIN users u ON u.id=m.account_id WHERE i.team_id=$1 AND `+privateSQL+` ORDER BY m.account_id`, team)
	if err != nil {
		return err
	}
	if err = confirmed("private", team, confirm, &ReviewRequired{Members: members, Access: []ReviewAccess{}}); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE team_members m SET sso_verified_at=NULL FROM team_company_identities i JOIN users u ON u.id=i.account_id WHERE m.team_id=$1 AND i.team_id=$1 AND i.account_id=m.account_id AND `+privateSQL, team); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM team_company_identities i USING users u WHERE u.id=i.account_id AND i.team_id=$1 AND `+privateSQL, team); err != nil || len(members) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT publish_team_hosts_peer_network($1)`, team)
	return err
}

func changedPrivate(before, after bool) audit.Change {
	return audit.Change{Field: "allow_private_accounts", Before: before, After: after}
}
