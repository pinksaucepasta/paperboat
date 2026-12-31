package teamidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elimity-com/scim"
	scimerrors "github.com/elimity-com/scim/errors"
	"github.com/elimity-com/scim/optional"
	"github.com/elimity-com/scim/schema"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/scim2/filter-parser/v2"

	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// The SCIM 2.0 server (RFC 7643, 7644) that Okta and Microsoft Entra talk to. The token says which team a request is about, and
// nothing else in the request can: a provider reaches the rows of its own team only. The library reads and checks requests
// against the schemas and serves the discovery pages; storing, paging and applying PATCH is here.

const (
	maxSCIMUsers       = 10000
	maxSCIMGroups      = 1000
	maxSCIMMemberships = 100000
	maxSCIMPage        = 100
	maxSCIMBody        = 1 << 20
)

type scimTeamKey struct{}

func scimTeam(r *http.Request) string {
	team, _ := r.Context().Value(scimTeamKey{}).(string)
	return team
}

// SCIMLimits bound a provider's requests: failures per network, and all requests per team.
type SCIMLimits struct {
	Failures, Requests *ratelimit.Limiter
	// Address is where a request comes from.
	Address func(*http.Request) string
}

func writeSCIMError(w http.ResponseWriter, status int, detail string) {
	raw, _ := json.Marshal(scimerrors.ScimError{Detail: detail, Status: status})
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeSCIMBusy(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	writeSCIMError(w, http.StatusTooManyRequests, "Too many requests. Try again after the time in Retry-After.")
}

// SCIMHandler serves everything below scimPath.
func (s *Service) SCIMHandler(limits SCIMLimits) (http.Handler, error) {
	schema.SetAllowStringValues(true) // Entra sends "False" for false
	server, err := scim.NewServer(&scim.ServerArgs{
		ServiceProviderConfig: &scim.ServiceProviderConfig{MaxResults: maxSCIMPage, SupportFiltering: true, SupportPatch: true,
			AuthenticationSchemes: []scim.AuthenticationScheme{{Type: scim.AuthenticationTypeOauthBearerToken, Name: "Bearer token", Description: "A token from the team's settings.", Primary: true},
				{Type: scim.AuthenticationTypeHTTPBasic, Name: "Password", Description: "The same token as the password, with any user name."}}},
		ResourceTypes: []scim.ResourceType{
			{ID: optional.NewString("User"), Name: "User", Endpoint: "/Users", Schema: schema.CoreUserSchema(), Handler: scimUsers{s},
				SchemaExtensions: []scim.SchemaExtension{{Schema: schema.ExtensionEnterpriseUser()}}},
			{ID: optional.NewString("Group"), Name: "Group", Endpoint: "/Groups", Schema: schema.CoreGroupSchema(), Handler: scimGroups{s}},
		},
	}, scim.WithBaseURL(s.scimURL))
	if err != nil {
		return nil, err
	}
	inner := standardAnswers(http.StripPrefix(scimPath, server))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		from := "scim:" + limits.Address(r)
		if ok, wait := limits.Failures.Check(from); !ok {
			writeSCIMBusy(w, wait)
			return
		}
		team, err := s.scimTeamOf(r.Context(), scimToken(r))
		if errors.Is(err, ErrSCIMOff) {
			limits.Failures.Allow(from)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeSCIMError(w, http.StatusUnauthorized, "The token is not valid. Create a new one in the team's settings.")
			return
		}
		if err != nil {
			//paperboat:allow-source-policy sensitive-log owner=teamidentity reason=fixed-text-and-database-error-only
			slog.ErrorContext(r.Context(), "a SCIM token was not checked", "error", err)
			writeSCIMError(w, http.StatusServiceUnavailable, "The token cannot be checked right now. Try again.")
			return
		}
		if ok, wait := limits.Requests.Allow(team); !ok {
			writeSCIMBusy(w, wait)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSCIMBody))
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			writeSCIMError(w, http.StatusRequestEntityTooLarge, "The request is larger than 1 MB.")
			return
		}
		if err != nil {
			writeSCIMError(w, http.StatusBadRequest, "The request ended early.")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), scimTeamKey{}, team))
		body = standardSCIM(r.Method, r.URL.Path, body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.serveSCIM(w, r, team, body, inner)
	}), nil
}

// scimToken is the token of a request. Some providers send only a user name and a password: the token is the password then,
// and the name says nothing.
func scimToken(r *http.Request) string {
	if _, password, ok := r.BasicAuth(); ok && len(r.Header.Values("Authorization")) == 1 {
		return password
	}
	return nodeauth.Bearer(r)
}

// scimTeamOf is the team a token belongs to, or ErrSCIMOff.
func (s *Service) scimTeamOf(ctx context.Context, token string) (team string, err error) {
	if !strings.HasPrefix(token, scimTokenPrefix) || len(token) > 100 {
		return "", ErrSCIMOff
	}
	hash := credentials.Hash(token)
	var stale bool
	err = s.db.Pool().QueryRow(ctx, `SELECT k.team_id,k.last_used_at IS NULL OR k.last_used_at<now()-interval '1 minute' FROM paperboat.team_scim_tokens k JOIN paperboat.teams t USING(team_id)
	 WHERE k.secret_hash=$1 AND t.deleted_at IS NULL`, hash).Scan(&team, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrSCIMOff
	}
	if err == nil && stale {
		_, err = s.db.Pool().Exec(ctx, `UPDATE paperboat.team_scim_tokens SET last_used_at=now() WHERE secret_hash=$1`, hash)
	}
	return team, err
}

// change runs one change of the provider under the team's lock, and leaves the rest to the next sync.
func (s *Service) scimChange(r *http.Request, change func(ctx context.Context, tx *db.Tx, team string) error) error {
	team := scimTeam(r)
	return scimFailure(r, s.db.InTx(r.Context(), func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, team); err != nil {
			return err
		}
		if err := change(ctx, tx, team); err != nil {
			return err
		}
		if err := changedSCIMTx(ctx, tx, team); err != nil {
			return err
		}
		return s.groupsChangedTx(ctx, tx, team)
	}))
}

// scimFailure is err as the provider gets it: a refusal as it is, a taken name as a conflict, and our own failure without its
// text, which goes to the log.
func scimFailure(r *http.Request, err error) error {
	var refusal scimerrors.ScimError
	switch {
	case err == nil || errors.As(err, &refusal):
		return err
	case isUniqueViolation(err):
		return scimerrors.ScimErrorUniqueness
	}
	slog.ErrorContext(r.Context(), "a SCIM request failed", "method", r.Method, "team", scimTeam(r), "error", err)
	return scimerrors.ScimError{Status: http.StatusInternalServerError, Detail: "The request was not applied. Try again."}
}

func scimID(prefix string) string { return prefix + uuid.NewString() }

func scimMeta(created, updated time.Time) scim.Meta {
	return scim.Meta{Created: &created, LastModified: &updated}
}

// eqFilter turns a provider's filter into SQL: comparisons with eq, joined with and, which is what Okta and Entra ask.
// columns names the condition for an attribute; $n in it is the value's place.
func eqFilter(e filter.Expression, columns map[string]string, args []any) (string, []any, error) {
	switch e := e.(type) {
	case *filter.LogicalExpression:
		if e.Operator != filter.AND {
			break
		}
		left, args, err := eqFilter(e.Left, columns, args)
		if err != nil {
			return "", nil, err
		}
		right, args, err := eqFilter(e.Right, columns, args)
		return left + right, args, err
	case *filter.AttributeExpression:
		name := strings.ToLower(e.AttributePath.AttributeName)
		if sub := e.AttributePath.SubAttributeName(); sub != "" {
			name += "." + strings.ToLower(sub)
		}
		text, usable := e.CompareValue.(string)
		if name == "active" {
			_, usable = e.CompareValue.(bool)
		}
		if condition := columns[name]; condition != "" && usable && e.Operator == filter.EQ && !strings.ContainsRune(text, 0) {
			args = append(args, e.CompareValue)
			return " AND " + strings.ReplaceAll(condition, "$n", "$"+strconv.Itoa(len(args))), args, nil
		}
	}
	return "", nil, scimerrors.ScimError{ScimType: scimerrors.ScimErrorInvalidFilter.ScimType, Status: 400, Detail: "Only eq is supported here, on userName, externalId, id, active, displayName, emails.value and members, joined with and."}
}

// scimPage reads one page: how many rows match, and those from startIndex on. query has the columns and %s for the filter.
func scimPage(r *http.Request, s *Service, params scim.ListRequestParams, table, columns string, conditions map[string]string, read func(context.Context, *db.Tx, pgx.Rows) ([]scim.Resource, error)) (scim.Page, error) {
	page := scim.Page{Resources: []scim.Resource{}}
	where, args := "", []any{scimTeam(r)}
	if params.FilterValidator != nil {
		var err error
		if where, args, err = eqFilter(params.FilterValidator.GetFilter(), conditions, args); err != nil {
			return page, err
		}
	}
	err := s.db.InTx(r.Context(), func(ctx context.Context, tx *db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` x WHERE team_id=$1`+where, args...).Scan(&page.TotalResults); err != nil || params.Count == 0 {
			return err
		}
		n := len(args)
		rows, err := tx.Query(ctx, `SELECT `+columns+` FROM `+table+` x WHERE team_id=$1`+where+` ORDER BY created_at,id OFFSET $`+strconv.Itoa(n+1)+` LIMIT $`+strconv.Itoa(n+2),
			append(args[:n:n], params.StartIndex-1, params.Count)...)
		if err != nil {
			return err
		}
		page.Resources, err = read(ctx, tx, rows)
		return err
	})
	return page, scimFailure(r, err)
}

type scimUsers struct{ s *Service }

const scimUserColumns = `id,attributes,created_at,updated_at`

func scanSCIMUser(row pgx.CollectableRow) (scim.Resource, error) {
	var out scim.Resource
	var raw []byte
	var created, updated time.Time
	if err := row.Scan(&out.ID, &raw, &created, &updated); err != nil {
		return out, err
	}
	out.Meta = scimMeta(created, updated)
	return out, json.Unmarshal(raw, &out.Attributes)
}

func scimUser(ctx context.Context, tx *db.Tx, team, id string) (scim.Resource, error) {
	rows, err := tx.Query(ctx, `SELECT `+scimUserColumns+` FROM team_scim_users WHERE team_id=$1 AND id=$2`, team, id)
	if err != nil {
		return scim.Resource{}, err
	}
	out, err := pgx.CollectExactlyOneRow(rows, scanSCIMUser)
	if errors.Is(err, pgx.ErrNoRows) {
		err = scimerrors.ScimErrorResourceNotFound(id)
	}
	return out, err
}

func (h scimUsers) Get(r *http.Request, id string) (out scim.Resource, err error) {
	err = scimFailure(r, h.s.db.InTx(r.Context(), func(ctx context.Context, tx *db.Tx) error {
		out, err = scimUser(ctx, tx, scimTeam(r), id)
		return err
	}))
	return out, err
}

func (h scimUsers) GetAll(r *http.Request, params scim.ListRequestParams) (scim.Page, error) {
	return scimPage(r, h.s, params, "team_scim_users", scimUserColumns, map[string]string{
		"id": "id=$n", "username": "lower(user_name)=lower($n)", "externalid": "external_id=$n", "emails": "email=lower($n)", "emails.value": "email=lower($n)", "active": "active=$n",
	}, func(_ context.Context, _ *db.Tx, rows pgx.Rows) ([]scim.Resource, error) {
		return pgx.CollectRows(rows, scanSCIMUser)
	})
}

func (h scimUsers) Create(r *http.Request, attributes scim.ResourceAttributes) (out scim.Resource, err error) {
	doc := newSCIMDoc(attributes)
	if err = doc.check(); err != nil {
		return out, err
	}
	err = h.s.scimChange(r, func(ctx context.Context, tx *db.Tx, team string) error {
		var there, gone int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM team_scim_users WHERE team_id=$1),(SELECT count(*) FROM team_directory_removed WHERE team_id=$1)`, team).Scan(&there, &gone); err != nil {
			return err
		}
		if there >= maxSCIMUsers {
			return scimerrors.ScimError{Status: http.StatusForbidden, Detail: "A team can have 10,000 people from its provider."}
		}
		if gone >= maxRemoved {
			return scimerrors.ScimError{Status: http.StatusForbidden, Detail: "Your provider has deleted too many people of this team to add new ones. Contact support."}
		}
		id := scimID("scu_")
		if _, err := tx.Exec(ctx, `INSERT INTO team_scim_users(team_id,id,user_name,external_id,email,active,attributes) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			team, id, doc.text("userName"), doc.text("externalId"), doc.email(), doc.active(), map[string]any(doc)); err != nil {
			return err
		}
		if err := expectedTx(ctx, tx, team, id); err != nil {
			return err
		}
		if doc.active() {
			if err := removedTx(ctx, tx, team, nil, []string{doc.email()}); err != nil {
				return err
			}
		}
		out, err = scimUser(ctx, tx, team, id)
		return err
	})
	return out, err
}

// store writes the user as it is now. Whoever is deactivated leaves the team in the same transaction.
func (h scimUsers) store(r *http.Request, id string, change func(doc scimDoc) (scimDoc, error)) (out scim.Resource, err error) {
	err = h.s.scimChange(r, func(ctx context.Context, tx *db.Tx, team string) error {
		before, err := scimUser(ctx, tx, team, id)
		if err != nil {
			return err
		}
		was := scimDoc(before.Attributes)
		wasActive, address := was.active(), was.email()
		doc, err := change(was)
		if err != nil {
			return err
		}
		if err = doc.check(); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE team_scim_users SET user_name=$3,external_id=$4,email=$5,active=$6,attributes=$7,updated_at=now() WHERE team_id=$1 AND id=$2`,
			team, id, doc.text("userName"), doc.text("externalId"), doc.email(), doc.active(), map[string]any(doc)); err != nil {
			return err
		}
		if err = expectedTx(ctx, tx, team, id); err != nil {
			return err
		}
		// Turned off under another address, as Entra renames whom it deletes: the one they sign in with stays off.
		var gone, active []string
		if doc.active() {
			active = []string{doc.email()}
		} else if address != doc.email() {
			gone = []string{address}
		}
		if err = removedTx(ctx, tx, team, gone, active); err != nil {
			return err
		}
		if wasActive && !doc.active() {
			if err = departTx(ctx, tx, team, id, address, reasonDeactivated); err != nil {
				return err
			}
			if err = teams.EndInvitationsTx(ctx, tx, team, []string{address}, reasonDeactivated); err != nil {
				return err
			}
		}
		out, err = scimUser(ctx, tx, team, id)
		return err
	})
	return out, err
}

func (h scimUsers) Replace(r *http.Request, id string, attributes scim.ResourceAttributes) (scim.Resource, error) {
	return h.store(r, id, func(was scimDoc) (scimDoc, error) {
		doc := newSCIMDoc(attributes)
		if _, said := doc["active"]; !said {
			doc["active"] = was.active()
		}
		return doc, nil
	})
}

func (h scimUsers) Patch(r *http.Request, id string, operations []scim.PatchOperation) (scim.Resource, error) {
	return h.store(r, id, func(doc scimDoc) (scimDoc, error) { return doc, doc.patch(operations) })
}

func (h scimUsers) Delete(r *http.Request, id string) error {
	return h.s.scimChange(r, func(ctx context.Context, tx *db.Tx, team string) error {
		var email, address string
		err := tx.QueryRow(ctx, `DELETE FROM team_scim_users WHERE team_id=$1 AND id=$2 RETURNING email,CASE WHEN active THEN email ELSE '' END`, team, id).Scan(&email, &address)
		if errors.Is(err, pgx.ErrNoRows) {
			return scimerrors.ScimErrorResourceNotFound(id)
		}
		if err != nil {
			return err
		}
		if err = removedTx(ctx, tx, team, []string{email}, nil); err != nil {
			return err
		}
		if err = departTx(ctx, tx, team, id, address, reasonDeleted); err != nil {
			return err
		}
		return teams.EndInvitationsTx(ctx, tx, team, []string{address}, reasonDeleted)
	})
}

// maxRemoved is how many deleted people are remembered per team (a variable only so a test can lower it). Nobody is
// forgotten to make room, or the longest gone could join by signing in: past it the provider adds nobody new.
var maxRemoved = 1_000_000

// removedTx remembers the addresses the directory deleted (accessOffSQL), and forgets those it has as active.
func removedTx(ctx context.Context, tx *db.Tx, team string, gone, active []string) error {
	if len(gone) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO team_directory_removed(team_id,address) SELECT k.team_id,`+removedAddressSQL("e")+` FROM team_scim k, unnest($2::text[]) e WHERE k.team_id=$1 AND e<>'' ON CONFLICT DO NOTHING`, team, gone); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM team_directory_removed WHERE team_id=$1 AND address IN (SELECT `+removedAddressSQL("e")+` FROM team_scim k, unnest($2::text[]) e WHERE k.team_id=$1)`, team, active)
	return err
}

type scimGroups struct{ s *Service }

const scimGroupColumns = `id,name,external_id,created_at,updated_at`

func scanSCIMGroup(row pgx.CollectableRow) (scim.Resource, error) {
	var out scim.Resource
	var name, external string
	var created, updated time.Time
	if err := row.Scan(&out.ID, &name, &external, &created, &updated); err != nil {
		return out, err
	}
	out.Attributes, out.Meta = scim.ResourceAttributes{"displayName": name}, scimMeta(created, updated)
	if external != "" {
		out.ExternalID = optional.NewString(external)
	}
	return out, nil
}

// withoutMembers is whether the provider asked for groups without their members, as Entra does.
func withoutMembers(r *http.Request) bool {
	names := func(list []string) bool {
		return slices.ContainsFunc(list, func(name string) bool { return name == "members" || strings.HasPrefix(name, "members.") })
	}
	wanted, unwanted := askedAttributes(r)
	return len(wanted) > 0 && !names(wanted) || len(wanted) == 0 && names(unwanted)
}

// read reads the groups of rows, with their members where the provider wants them.
func (h scimGroups) read(ctx context.Context, tx *db.Tx, r *http.Request, rows pgx.Rows) ([]scim.Resource, error) {
	groups, err := pgx.CollectRows(rows, scanSCIMGroup)
	if err != nil || len(groups) == 0 || withoutMembers(r) {
		return groups, err
	}
	at, ids := map[string]int{}, []string{}
	members := make([][]map[string]any, len(groups))
	for i, g := range groups {
		at[g.ID], members[i] = i, []map[string]any{}
		ids = append(ids, g.ID)
	}
	rows, err = tx.Query(ctx, `SELECT group_id,user_id FROM team_scim_members WHERE team_id=$1 AND group_id=ANY($2) ORDER BY group_id,user_id`, scimTeam(r), ids)
	if err != nil {
		return nil, err
	}
	here := h.s.scimURL + "/Users/"
	var group, user string
	if _, err = pgx.ForEachRow(rows, []any{&group, &user}, func() error {
		members[at[group]] = append(members[at[group]], map[string]any{"value": user, "$ref": here + url.PathEscape(user), "type": "User"})
		return nil
	}); err != nil {
		return nil, err
	}
	for i := range groups {
		groups[i].Attributes["members"] = members[i]
	}
	return groups, nil
}

func (h scimGroups) one(ctx context.Context, tx *db.Tx, r *http.Request, id string) (scim.Resource, error) {
	rows, err := tx.Query(ctx, `SELECT `+scimGroupColumns+` FROM team_scim_groups WHERE team_id=$1 AND id=$2`, scimTeam(r), id)
	if err != nil {
		return scim.Resource{}, err
	}
	groups, err := h.read(ctx, tx, r, rows)
	if err == nil && len(groups) == 0 {
		err = scimerrors.ScimErrorResourceNotFound(id)
	}
	if err != nil {
		return scim.Resource{}, err
	}
	return groups[0], nil
}

func (h scimGroups) Get(r *http.Request, id string) (out scim.Resource, err error) {
	err = scimFailure(r, h.s.db.InTx(r.Context(), func(ctx context.Context, tx *db.Tx) error {
		out, err = h.one(ctx, tx, r, id)
		return err
	}))
	return out, err
}

func (h scimGroups) GetAll(r *http.Request, params scim.ListRequestParams) (scim.Page, error) {
	member := "EXISTS(SELECT 1 FROM team_scim_members m WHERE m.team_id=x.team_id AND m.group_id=x.id AND m.user_id=$n)"
	return scimPage(r, h.s, params, "team_scim_groups", scimGroupColumns, map[string]string{
		"id": "id=$n", "displayname": "lower(name)=lower($n)", "externalid": "external_id=$n", "members": member, "members.value": member,
	}, func(ctx context.Context, tx *db.Tx, rows pgx.Rows) ([]scim.Resource, error) {
		return h.read(ctx, tx, r, rows)
	})
}

func groupName(value any) (string, error) {
	name, _ := value.(string)
	if name = strings.TrimSpace(name); name == "" || len([]rune(name)) > maxSCIMValue || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) {
		return "", scimRefusal("displayName must be 1 to 320 characters.")
	}
	return name, nil
}

func externalID(value any) (string, error) {
	id, _ := value.(string)
	if len([]rune(id)) > maxSCIMValue || strings.ContainsRune(id, 0) {
		return "", scimRefusal("externalId is longer than 320 characters or not text.")
	}
	return id, nil
}

// resolveMembers finds the people whom a group names: by our id, as the standard says, or by the provider's own id or the user
// name. unknown are those the provider has not sent yet.
func resolveMembers(ctx context.Context, tx *db.Tx, team string, values []string) (users, unknown []string, err error) {
	rows, err := tx.Query(ctx, `SELECT v,coalesce(u.id,'') FROM unnest($2::text[]) v LEFT JOIN LATERAL (SELECT id FROM team_scim_users
	 WHERE team_id=$1 AND (id=v OR external_id=v OR lower(user_name)=lower(v)) ORDER BY id=v DESC,external_id=v DESC LIMIT 1) u ON true`, team, values)
	if err != nil {
		return nil, nil, err
	}
	var value, user string
	users, unknown = []string{}, []string{}
	_, err = pgx.ForEachRow(rows, []any{&value, &user}, func() error {
		if user == "" {
			unknown = append(unknown, value)
		} else {
			users = append(users, user)
		}
		return nil
	})
	return users, unknown, err
}

// addMembers adds people; those the provider sends only later join the group when they arrive (expectedTx).
func addMembers(ctx context.Context, tx *db.Tx, team, group string, values []string) error {
	users, unknown, err := resolveMembers(ctx, tx, team, values)
	if err != nil {
		return err
	}
	return putMembers(ctx, tx, team, group, users, unknown)
}

func putMembers(ctx context.Context, tx *db.Tx, team, group string, users, unknown []string) error {
	var all int
	if err := tx.QueryRow(ctx, `WITH added AS (INSERT INTO team_scim_members(team_id,group_id,user_id) SELECT DISTINCT $1,$2,u FROM unnest($3::text[]) u ON CONFLICT DO NOTHING RETURNING 1),
	 expected AS (INSERT INTO team_scim_expected(team_id,group_id,value) SELECT $1,$2,v FROM unnest($4::text[]) v ON CONFLICT DO NOTHING RETURNING 1)
	 SELECT (SELECT count(*) FROM team_scim_members WHERE team_id=$1)+(SELECT count(*) FROM team_scim_expected WHERE team_id=$1)+(SELECT count(*) FROM added)+(SELECT count(*) FROM expected)`, team, group, users, unknown).Scan(&all); err != nil {
		return err
	}
	if all > maxSCIMMemberships {
		return scimerrors.ScimError{Status: http.StatusForbidden, Detail: "The groups of a team can have 100,000 members in all."}
	}
	return nil
}

// expectedTx puts a person into the groups that named them before the provider sent them.
func expectedTx(ctx context.Context, tx *db.Tx, team, user string) error {
	_, err := tx.Exec(ctx, `WITH here AS (DELETE FROM team_scim_expected e USING team_scim_users u WHERE u.team_id=$1 AND u.id=$2 AND e.team_id=$1
	  AND lower(e.value) IN (lower(u.user_name),lower(u.external_id)) AND (lower(e.value)=lower(u.user_name) OR e.value=u.external_id) RETURNING e.group_id)
	 INSERT INTO team_scim_members(team_id,group_id,user_id) SELECT DISTINCT $1,group_id,$2 FROM here ON CONFLICT DO NOTHING`, team, user)
	return err
}

// dropMembers takes the named people out of a group; keep turns it around: everybody but them.
func dropMembers(ctx context.Context, tx *db.Tx, team, group string, users, unknown []string, keep bool) error {
	for query, named := range map[string][]string{`DELETE FROM team_scim_members WHERE team_id=$1 AND group_id=$2 AND (user_id=ANY($3))<>$4`: users,
		`DELETE FROM team_scim_expected WHERE team_id=$1 AND group_id=$2 AND (lower(value) IN (SELECT lower(v) FROM unnest($3::text[]) v))<>$4`: unknown} {
		if _, err := tx.Exec(ctx, query, team, group, named, keep); err != nil {
			return err
		}
	}
	return nil
}

func (h scimGroups) Create(r *http.Request, attributes scim.ResourceAttributes) (out scim.Resource, err error) {
	name, err := groupName(attributes["displayName"])
	if err != nil {
		return out, err
	}
	external, err := externalID(attributes["externalId"])
	if err != nil {
		return out, err
	}
	members, err := memberIDs(attributes["members"])
	if err != nil {
		return out, err
	}
	err = h.s.scimChange(r, func(ctx context.Context, tx *db.Tx, team string) error {
		var there int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_scim_groups WHERE team_id=$1`, team).Scan(&there); err != nil {
			return err
		}
		if there >= maxSCIMGroups {
			return scimerrors.ScimError{Status: http.StatusForbidden, Detail: "A team can have 1,000 groups from its provider."}
		}
		id := scimID("scg_")
		if _, err := tx.Exec(ctx, `INSERT INTO team_scim_groups(team_id,id,name,external_id) VALUES($1,$2,$3,$4)`, team, id, name, external); err != nil {
			return err
		}
		if err := addMembers(ctx, tx, team, id, members); err != nil {
			return err
		}
		out, err = h.one(ctx, tx, r, id)
		return err
	})
	return out, err
}

func (h scimGroups) change(r *http.Request, id string, change func(ctx context.Context, tx *db.Tx, team string) error) (out scim.Resource, err error) {
	err = h.s.scimChange(r, func(ctx context.Context, tx *db.Tx, team string) error {
		tag, err := tx.Exec(ctx, `UPDATE team_scim_groups SET updated_at=now() WHERE team_id=$1 AND id=$2`, team, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return scimerrors.ScimErrorResourceNotFound(id)
		}
		if err = change(ctx, tx, team); err != nil {
			return err
		}
		out, err = h.one(ctx, tx, r, id)
		return err
	})
	return out, err
}

func setMembers(ctx context.Context, tx *db.Tx, team, id string, values []string) error {
	users, unknown, err := resolveMembers(ctx, tx, team, values)
	if err != nil {
		return err
	}
	if err = dropMembers(ctx, tx, team, id, users, unknown, true); err != nil {
		return err
	}
	return putMembers(ctx, tx, team, id, users, unknown)
}

func (h scimGroups) Replace(r *http.Request, id string, attributes scim.ResourceAttributes) (scim.Resource, error) {
	return h.change(r, id, func(ctx context.Context, tx *db.Tx, team string) error {
		name, err := groupName(attributes["displayName"])
		if err != nil {
			return err
		}
		external, err := externalID(attributes["externalId"])
		if err != nil {
			return err
		}
		members, err := memberIDs(attributes["members"])
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE team_scim_groups SET name=$3,external_id=$4 WHERE team_id=$1 AND id=$2`, team, id, name, external); err != nil {
			return err
		}
		if attributes["members"] == nil {
			return nil // it said nothing about them; an empty list empties the group
		}
		return setMembers(ctx, tx, team, id, members)
	})
}

// Patch answers without a body: a group can have thousands of members, and Entra advises against sending them back.
func (h scimGroups) Patch(r *http.Request, id string, operations []scim.PatchOperation) (scim.Resource, error) {
	_, err := h.change(r, id, func(ctx context.Context, tx *db.Tx, team string) error {
		for _, op := range operations {
			if err := eachTarget(op, func(path filter.Path, value any) error { return patchGroup(ctx, tx, team, id, op.Op, path, value) }); err != nil {
				return err
			}
		}
		return nil
	})
	return scim.Resource{}, err
}

func patchGroup(ctx context.Context, tx *db.Tx, team, id, op string, path filter.Path, value any) error {
	switch strings.ToLower(path.AttributePath.AttributeName) {
	case "displayname":
		if op == scim.PatchOperationRemove {
			return scimerrors.ScimErrorMutability
		}
		name, err := groupName(value)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE team_scim_groups SET name=$3 WHERE team_id=$1 AND id=$2`, team, id, name)
		return err
	case "externalid":
		external, err := externalID(value)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE team_scim_groups SET external_id=$3 WHERE team_id=$1 AND id=$2`, team, id, external)
		return err
	case "members":
		return patchMembers(ctx, tx, team, id, op, path, value)
	}
	return nil
}

func patchMembers(ctx context.Context, tx *db.Tx, team, id, op string, path filter.Path, value any) error {
	if path.ValueExpression != nil {
		one, ok := path.ValueExpression.(*filter.AttributeExpression)
		if !ok || op != scim.PatchOperationRemove || one.Operator != filter.EQ || !strings.EqualFold(one.AttributePath.AttributeName, "value") {
			return scimerrors.ScimErrorInvalidFilter
		}
		value = map[string]any{"value": one.CompareValue}
	}
	members, err := memberIDs(value)
	if err != nil {
		return err
	}
	switch {
	case op == scim.PatchOperationReplace:
		return setMembers(ctx, tx, team, id, members)
	case op == scim.PatchOperationAdd:
		return addMembers(ctx, tx, team, id, members)
	case value == nil:
		return dropMembers(ctx, tx, team, id, []string{}, []string{}, true)
	}
	users, _, err := resolveMembers(ctx, tx, team, members)
	if err != nil {
		return err
	}
	return dropMembers(ctx, tx, team, id, users, members, false)
}

func (h scimGroups) Delete(r *http.Request, id string) error {
	return h.s.scimChange(r, func(ctx context.Context, tx *db.Tx, team string) error {
		tag, err := tx.Exec(ctx, `DELETE FROM team_scim_groups WHERE team_id=$1 AND id=$2`, team, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = scimerrors.ScimErrorResourceNotFound(id)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM team_directory_group_roles WHERE team_id=$1 AND group_id=$2`, team, id)
		return err
	})
}
