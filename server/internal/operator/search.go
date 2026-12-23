package operator

import (
	"context"
	"net/netip"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Found is one record a search leads to: what it is, its name and the line below it.
type Found struct {
	Kind   string `json:"kind"` // user, team, machine, tunnel, support_reference or region
	ID     string `json:"id"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	// MachineID is the machine a tunnel leads to: a tunnel is shown on its page.
	MachineID string `json:"machine_id,omitempty"`
}

type SearchResult struct {
	Results []Found `json:"results"`
}

// searchPerKind bounds what each kind may add: a search leads to a record, the list pages show all of them.
const searchPerKind = 6

// searches is what each kind matches, and the list whose readers may find it. $1 is the word as a pattern, $2 the word
// itself: what is never typed in part (a Stripe customer, a support reference, a request id) must match whole, by its index. Each query
// names both.
var searches = []struct{ kind, list, query string }{
	{"user", "accounts", `SELECT u.id,coalesce(nullif(u.display_name,''),u.primary_email),u.primary_email FROM users u
 WHERE u.status<>'deleted' AND u.role<>'system_worker' AND (u.primary_email ILIKE $1 ESCAPE '\' OR u.display_name ILIKE $1 ESCAPE '\' OR u.id=$2
  OR u.id=(SELECT user_id FROM billing_workspaces WHERE provider_customer_id=$2)) ORDER BY u.created_at DESC,u.id DESC`},
	{"team", "teams", `SELECT t.team_id,coalesce(nullif(t.display_name,''),'Team of '||o.primary_email),o.primary_email FROM teams t JOIN users o ON o.id=t.owner_account
 WHERE t.deleted_at IS NULL AND (t.display_name ILIKE $1 ESCAPE '\' OR t.team_id=$2 OR t.team_id=(SELECT team_id FROM billing_workspaces WHERE provider_customer_id=$2)) ORDER BY t.created_at DESC,t.team_id DESC`},
	{"machine", "machines", `SELECT m.id,m.alias,u.primary_email FROM user_machines m JOIN users u ON u.id=m.user_id
 WHERE m.deleted_at IS NULL AND m.revoked_at IS NULL AND (m.alias ILIKE $1 ESCAPE '\' OR m.id=$2) ORDER BY m.id`},
	{"tunnel", "tunnels", `SELECT t.id,t.name,a.address||', '||u.primary_email,t.created_by_host_id FROM tunnels t CROSS JOIN LATERAL (SELECT ` + tunnelAddress + ` AS address) a JOIN users u ON u.id=t.account_id
 WHERE $1<>'' AND t.deleted_at IS NULL AND t.id IN (SELECT id FROM tunnels WHERE id=$2 OR name=$2 OR stable_endpoint='https://'||$2
  UNION ALL SELECT tunnel_id FROM tunnel_domains WHERE deleted_at IS NULL AND hostname=$2) ORDER BY t.created_at DESC,t.id DESC`},
	{"support_reference", "account", `SELECT o.support_reference,o.support_reference,coalesce(max(u.primary_email),'') FROM support_report_occurrences o LEFT JOIN users u ON u.id=o.owner_id
 WHERE $1<>'' AND (o.support_reference=$2 OR o.request_id=$2 AND o.request_id<>'') AND o.expires_at>now() GROUP BY 1`},
	{"region", "capacity", `SELECT r.id,r.display_name,'Region' FROM operator_regions r WHERE $2<>'' AND (r.id ILIKE $1 ESCAPE '\' OR r.display_name ILIKE $1 ESCAPE '\') ORDER BY r.display_name`},
}

// signedInFrom is who signed in from an address lately: the audit log keeps older sign-ins packed, away from the index.
const signedInFrom = `SELECT u.id,coalesce(nullif(u.display_name,''),u.primary_email),'Signed in from '||$1 FROM users u JOIN (
 SELECT actor_user_id,max(created_at) AS at FROM audit_events WHERE client_ip=$1 AND actor_type='user' GROUP BY 1) e ON e.actor_user_id=u.id ORDER BY e.at DESC`

// readSearch finds records by anything staff may have in hand: e-mail, name, id, tunnel address, support reference, request
// id, IP address or Stripe customer. The reader's role decides which kinds can be found.
func readSearch(ctx context.Context, tx *db.Tx, role auth.Role, target string) (SearchResult, error) {
	out := SearchResult{Results: []Found{}}
	f, err := parseFilter(target, "q")
	if err != nil {
		return out, ErrInvalid
	}
	q := f["q"]
	if link, err := url.Parse(q); err == nil && link.Host != "" {
		q = link.Hostname() // a pasted address
	}
	if len([]rune(q)) < 2 {
		return out, nil
	}
	if ip, err := netip.ParseAddr(q); err == nil {
		if role != auth.RoleAdmin {
			return out, nil // the addresses customers use are for admins
		}
		return out, collectFound(ctx, tx, &out, "user", signedInFrom, ip.String())
	}
	for _, s := range searches {
		if allowed(role, s.list) {
			if err := collectFound(ctx, tx, &out, s.kind, s.query, contains(q), q); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

func collectFound(ctx context.Context, tx *db.Tx, out *SearchResult, kind, query string, args ...any) error {
	rows, err := tx.Query(ctx, query+` LIMIT `+strconv.Itoa(searchPerKind), args...)
	if err != nil {
		return err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Found, error) {
		v := Found{Kind: kind}
		err := row.Scan([]any{&v.ID, &v.Title, &v.Detail, &v.MachineID}[:len(row.FieldDescriptions())]...)
		return v, err
	})
	out.Results = append(out.Results, found...)
	return err
}
