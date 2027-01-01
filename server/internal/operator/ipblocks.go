package operator

import (
	"context"
	"net/netip"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ipblocks"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

// RecentIP is an address an account signed in or logged in from, with when it was last seen and how often.
type RecentIP struct {
	IP       string    `json:"ip"`
	LastSeen time.Time `json:"last_seen"`
	Count    int64     `json:"count"`
	// Blocked: a running block contains the address.
	Blocked bool `json:"blocked"`
	// Own: the installation itself, which no block may touch.
	Own bool `json:"own"`
}

// AccountIPs are the addresses of an account's recent sign-ins, sign-ups and CLI logins, read from the audit log (whose
// retention bounds how far back they go). Only operators see them.
type AccountIPs struct {
	AccountID string     `json:"account_id"`
	IPs       []RecentIP `json:"ips"`
}

// maxRecentIPs bounds the addresses one account shows.
const maxRecentIPs = 25

var loginEvents = []string{"user.signed_in", "device_sign_in.completed", "cli.approved", "api_token.signed_in", "recipe.session_started"}

func readAccountIPs(ctx context.Context, tx *db.Tx, account string) (AccountIPs, error) {
	out := AccountIPs{AccountID: account, IPs: []RecentIP{}}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1)`, account).Scan(&exists); err != nil {
		return out, err
	}
	if !exists {
		return out, ErrNotFound
	}
	rows, err := tx.Query(ctx, `SELECT client_ip,max(created_at),count(*) FROM audit_events
 WHERE actor_user_id=$1 AND event_type=ANY($2::text[]) AND client_ip IS NOT NULL GROUP BY client_ip`, account, loginEvents)
	if err != nil {
		return out, err
	}
	if out.IPs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (v RecentIP, err error) {
		return v, row.Scan(&v.IP, &v.LastSeen, &v.Count)
	}); err != nil {
		return out, err
	}
	var packed audit.Read
	packed.Filter(`actor_user_id=?`, account, func(e *audit.Head) bool { return e.ActorUserID == account }, audit.Term(audit.TermActor, account))
	var logins []int32
	for _, t := range loginEvents {
		logins = append(logins, audit.Term(audit.TermType, t))
	}
	packed.Filter(`event_type=ANY(?::text[])`, loginEvents, func(e *audit.Head) bool { return slices.Contains(loginEvents, e.EventType) }, logins...)
	if err = packed.PackedTx(ctx, tx, func(e audit.Row) {
		if e.IP == "" {
			return
		}
		at := slices.IndexFunc(out.IPs, func(v RecentIP) bool { return v.IP == e.IP })
		if at < 0 {
			at = len(out.IPs)
			out.IPs = append(out.IPs, RecentIP{IP: e.IP, LastSeen: e.CreatedAt})
		}
		out.IPs[at].Count++
		if e.CreatedAt.After(out.IPs[at].LastSeen) {
			out.IPs[at].LastSeen = e.CreatedAt
		}
	}); err != nil {
		return out, err
	}
	slices.SortFunc(out.IPs, func(a, b RecentIP) int { return b.LastSeen.Compare(a.LastSeen) })
	out.IPs = out.IPs[:min(len(out.IPs), maxRecentIPs)]
	own, err := ipblocks.Own(ctx, tx)
	if err != nil {
		return out, err
	}
	for i := range out.IPs {
		if addr, err := netip.ParseAddr(out.IPs[i].IP); err == nil {
			addr = addr.Unmap().WithZone("")
			out.IPs[i].Own = ipblocks.Overlaps(own, netip.PrefixFrom(addr, addr.BitLen()))
		}
		err = ipblocks.Check(ctx, tx, out.IPs[i].IP)
		out.IPs[i].Blocked = err == ipblocks.ErrBlocked
		if err != nil && err != ipblocks.ErrBlocked {
			return out, err
		}
	}
	return out, nil
}

// Block is something an operator shut out: a client network (kind ip), or an address of a customer that shows a notice
// instead of their app (kind address).
type Block struct {
	ID     string `json:"id"` // the block's id, or the address itself
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
	// Legal: taken down on a legal order.
	Legal     bool       `json:"legal"`
	Owner     *Person    `json:"owner,omitempty"`
	BlockedBy string     `json:"blocked_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Running   bool       `json:"running"`
	Revision  int64      `json:"revision"` // what unblocking an address must name
}

// BlockPage lists the blocks, newest first.
type BlockPage = paging.Page[Block]

const (
	ipBlockRows = `SELECT i.id,'ip' AS kind,host(i.cidr)||CASE WHEN masklen(i.cidr)=CASE family(i.cidr) WHEN 4 THEN 32 ELSE 128 END THEN '' ELSE '/'||masklen(i.cidr) END AS value,i.reason,false AS legal,NULL::text AS account_id,
 i.created_by,i.created_at,i.expires_at,(i.revoked_at IS NULL AND (i.expires_at IS NULL OR i.expires_at>now())) AS running,0::bigint AS revision FROM ip_blocks i`
	addressBlockRows = `SELECT h.hostname,'address',h.hostname,h.reason,h.legal,h.account_id,NULL::text,h.updated_at,NULL::timestamptz,h.blocked,h.version FROM publication_blocks h`
)

// readBlocks filters: q (contains), state (running by default, ended). Networks are for admins, as blocking one is.
func readBlocks(ctx context.Context, tx *db.Tx, role auth.Role, target, after string, limit int) (p BlockPage, err error) {
	f, err := parseFilter(target, "q", "state")
	if err != nil {
		return p, ErrInvalid
	}
	from := ipBlockRows + ` UNION ALL ` + addressBlockRows
	if role != auth.RoleAdmin {
		from = `SELECT * FROM (` + ipBlockRows + ` WHERE false) none UNION ALL ` + addressBlockRows
	}
	rows := rowSet{from: ` (` + from + `) k WHERE true`}
	if err = stateFilter(&rows, f["state"], map[string]string{"": `k.running`, "ended": `NOT k.running`}); err != nil {
		return p, err
	}
	rows.search(f["q"], "k.value", "k.reason")
	var owners []*Person
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-blocks"}, "k.created_at", "k.id", `k.kind,k.value,k.reason,k.legal,coalesce(u.id,''),coalesce(u.display_name,''),coalesce(u.primary_email,''),
 coalesce(nullif(a.display_name,''),a.email,''),k.created_at,k.expires_at,k.running,k.revision FROM p JOIN (`+from+`) k ON k.id=p.id LEFT JOIN users u ON u.id=k.account_id LEFT JOIN operator_accounts a ON a.id=k.created_by`, after, limit,
		func(v *Block) []any {
			o := new(Person)
			owners = append(owners, o)
			return []any{&v.ID, &v.Kind, &v.Value, &v.Reason, &v.Legal, &o.ID, &o.Name, &o.Email, &v.BlockedBy, &v.CreatedAt, &v.ExpiresAt, &v.Running, &v.Revision}
		})
	for i := range p.Items {
		if owners[i].ID != "" {
			p.Items[i].Owner = owners[i]
		}
	}
	return p, err
}
