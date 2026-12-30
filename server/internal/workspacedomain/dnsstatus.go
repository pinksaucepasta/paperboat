package workspacedomain

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// Record status: what DNS answers for a record's name compared with what the user was asked to add.
const (
	RecordVerified     = "verified"
	RecordWrongAddress = "wrong_address"
	RecordMissing      = "missing"
	RecordPending      = "pending"     // not checked yet, or the resolver failed (proves nothing)
	RecordNotChecked   = "not_checked" // optional record nothing uses (the apex without a root-domain tunnel)
	RecordRootCNAME    = "root_cname"  // a literal CNAME at the root: it leads here and breaks the domain's other records
)

// regionRouting is the purpose of the record of one region of the workspace's own edges. It is looked up like a required one, but the
// domain is healthy without it.
const regionRouting = "region_routing"

// checked reports whether r's status comes from looking it up.
func (r Record) checked() bool { return r.Required || r.Purpose == regionRouting }

// DNS health of a whole domain over its required records: wrong_address outranks missing outranks checking.
const (
	HealthHealthy      = "healthy"
	HealthWrongAddress = "wrong_address"
	HealthMissing      = "missing"
	HealthChecking     = "checking"
)

const (
	maxObservedValues = 16
	// Stored observation lines are "<record name> <TYPE> <value>"; these values mark a lookup without answers.
	observedNone        = "(none)"
	observedUnavailable = "(unavailable)"

	cloudflareProxyNote = "This record is proxied by Cloudflare. Set it to DNS only (gray cloud)."
)

// cloudflareProxyRanges are Cloudflare's published proxy IP ranges.
// Source: https://www.cloudflare.com/ips-v4 and https://www.cloudflare.com/ips-v6 (checked 2026-12-31).
var cloudflareProxyRanges = mustParsePrefixes(
	// IPv4
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"108.162.192.0/18",
	"131.0.72.0/22",
	"141.101.64.0/18",
	"162.158.0.0/15",
	"172.64.0.0/13",
	"173.245.48.0/20",
	"188.114.96.0/20",
	"190.93.240.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	// IPv6
	"2400:cb00::/32",
	"2405:8100::/32",
	"2405:b500::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
)

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, cidr := range cidrs {
		out[i] = netip.MustParsePrefix(cidr)
	}
	return out
}

func isCloudflareProxy(values []string) bool {
	for _, v := range values {
		addr, err := netip.ParseAddr(v)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		for _, prefix := range cloudflareProxyRanges {
			if prefix.Contains(addr) {
				return true
			}
		}
	}
	return false
}

// observeRouting looks up the required routing records' names once per type, the wildcard through a fresh random label (so no
// explicit record can stand in for it). A root name (ANAME) is asked at its own name servers (own), also while nothing uses
// it, and its target's addresses with it. ctx bounds all of it. It never touches ownership.
func observeRouting(ctx context.Context, lookup, own DNSLookup, records []Record) []string {
	seen := map[string]bool{}
	out := []string{}
	observe := func(ask DNSLookup, name, typ, query string) ([]string, bool) {
		key := name + " " + typ
		qtype, ok := dns.StringToType[typ]
		if seen[key] || !ok {
			return nil, false
		}
		seen[key] = true
		values, err := ask(ctx, query, qtype)
		switch {
		case err != nil:
			out = append(out, key+" "+observedUnavailable)
			return nil, false
		case len(values) == 0:
			out = append(out, key+" "+observedNone)
		default:
			for _, v := range values[:min(len(values), maxObservedValues)] {
				out = append(out, key+" "+v)
			}
		}
		return values, true
	}
	for _, r := range records {
		if r.Type == "ANAME" {
			observe(lookup, r.Value, "A", r.Value)
			observe(lookup, r.Value, "AAAA", r.Value)
			// A flattened name answers with addresses, only a literal CNAME with a CNAME: the resolvers follow that one.
			ask := own
			if cnames, _ := observe(own, r.Name, "CNAME", r.Name); len(cnames) > 0 {
				ask = lookup
			}
			observe(ask, r.Name, "A", r.Name)
			observe(ask, r.Name, "AAAA", r.Name)
			continue
		}
		if r.Purpose == "verification" || !r.checked() {
			continue
		}
		query := r.Name
		if strings.HasPrefix(r.Name, "*.") {
			query = "_pb-probe-" + strings.ToLower(rand.Text()[:12]) + r.Name[1:]
		}
		values, answered := observe(lookup, r.Name, r.Type, query)
		if r.Type == "CNAME" && answered && len(values) == 0 {
			// Cloudflare flattens a proxied CNAME into A/AAAA proxy addresses.
			observe(lookup, r.Name, "A", query)
			observe(lookup, r.Name, "AAAA", query)
		}
		if r.Purpose == privateRouting {
			observe(lookup, r.Name, "AAAA", query)
			observe(lookup, r.Name, "CNAME", query)
		}
	}
	return out
}

// keepRegions gives a region's record its last answer back when its lookup failed: tunnel addresses follow it.
func keepRegions(lines, before []string, records []Record) []string {
	for _, r := range records {
		key := r.Name + " CNAME "
		if i := slices.Index(lines, key+observedUnavailable); i >= 0 && r.Purpose == regionRouting && slices.Contains(before, key+r.Value) {
			lines[i] = key + r.Value
		}
	}
	return lines
}

type observation struct {
	unavailable bool
	values      []string
}

// parseObserved keys observations by "<name> <TYPE>"; lines of other shapes or types are ignored.
func parseObserved(lines []string) map[string]*observation {
	out := map[string]*observation{}
	for _, line := range lines {
		parts := strings.SplitN(line, " ", 3)
		if len(parts) != 3 || (parts[1] != "A" && parts[1] != "AAAA" && parts[1] != "CNAME") {
			continue
		}
		key := parts[0] + " " + parts[1]
		o := out[key]
		if o == nil {
			o = &observation{}
			out[key] = o
		}
		switch parts[2] {
		case observedUnavailable:
			o.unavailable = true
		case observedNone:
		default:
			o.values = append(o.values, normalizeValue(parts[2]))
		}
	}
	return out
}

func normalizeValue(v string) string {
	if a, err := netip.ParseAddr(v); err == nil {
		return a.Unmap().String()
	}
	return strings.ToLower(strings.TrimSuffix(v, "."))
}

// edgeAddresses are the addresses of all edges that serve the domain's workspace, Paperboat's or its own, in DNS right now or not.
func (s *Service) edgeAddresses(ctx context.Context, row dbsqlc.WorkspaceDomain) ([]string, error) {
	rows, err := s.db.Pool().Query(ctx, `SELECT host(a) FROM paperboat.control_tunnel_nodes n
CROSS JOIN unnest(ARRAY[n.public_ingress_ipv4,n.public_ingress_ipv6]) a
WHERE n.roles @> ARRAY['edge']::text[] AND a IS NOT NULL AND CASE WHEN paperboat.workspace_edge_mode($1,$2)='managed-only'
 THEN EXISTS(SELECT 1 FROM paperboat.managed_node_authority m WHERE m.node_id=n.id AND m.retired_at IS NULL)
 ELSE EXISTS(SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active'
  WHERE i.node_id=n.id AND p.capability='tunnel' AND p.scope_kind=CASE WHEN $2::text IS NULL THEN 'account' ELSE 'team' END AND p.scope_id=coalesce($2::text,$1::text)) END`, row.AccountID, row.OwnerTeamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// applyStatus sets each record's status and observed values and returns the domain’s DNS health. edges are the addresses
// a root name may answer besides its target's (apexState).
func applyStatus(row dbsqlc.WorkspaceDomain, records []Record, observedLines, edges []string) string {
	observed := parseObserved(observedLines)
	expected := map[string]map[string]bool{} // per name: every value any required record there accepts
	for _, r := range records {
		if r.Purpose == "verification" || !r.checked() || r.Type == "ANAME" {
			continue
		}
		if expected[r.Name] == nil {
			expected[r.Name] = map[string]bool{}
		}
		expected[r.Name][normalizeValue(r.Value)] = true
	}
	for i := range records {
		r := &records[i]
		r.ObservedValues = []string{}
		r.Note = ""
		if r.Type == "ANAME" {
			apexState(r, observed, edges)
			continue
		}
		o := observed[r.Name+" "+r.Type]
		if o != nil {
			r.ObservedValues = append(r.ObservedValues, o.values...)
		}
		switch {
		case r.Purpose == "verification":
			r.Status = verificationStatus(row)
		case !r.checked():
			r.Status = RecordNotChecked
		case o == nil || o.unavailable:
			r.Status = RecordPending
		default:
			r.Status = routingStatus(o.values, expected[r.Name], []string{normalizeValue(r.Value)})
			if r.Type == "CNAME" && len(o.values) == 0 {
				var addrs []string
				for _, other := range []*observation{observed[r.Name+" A"], observed[r.Name+" AAAA"]} {
					if other != nil {
						addrs = append(addrs, other.values...)
					}
				}
				if isCloudflareProxy(addrs) {
					r.ObservedValues, r.Status, r.Note = append(r.ObservedValues, addrs...), RecordWrongAddress, cloudflareProxyNote
				}
			}
			if r.Purpose == privateRouting { // as each computer checks it: that one address, by itself
				for _, other := range []*observation{observed[r.Name+" AAAA"], observed[r.Name+" CNAME"]} {
					if other != nil && len(other.values) > 0 {
						r.ObservedValues, r.Status = append(r.ObservedValues, other.values...), RecordWrongAddress
					}
				}
			}
			if r.Status == RecordWrongAddress && r.Note == "" {
				var stray []string
				for _, v := range r.ObservedValues {
					if !expected[r.Name][v] {
						stray = append(stray, v)
					}
				}
				if isCloudflareProxy(stray) {
					r.Note = cloudflareProxyNote
				}
			}
		}
	}
	health := HealthHealthy
	rank := map[string]int{HealthHealthy: 0, HealthChecking: 1, HealthMissing: 2, HealthWrongAddress: 3}
	for _, r := range records {
		h := map[string]string{RecordVerified: HealthHealthy, RecordRootCNAME: HealthHealthy, RecordPending: HealthChecking, RecordMissing: HealthMissing, RecordWrongAddress: HealthWrongAddress}[r.Status]
		if r.Required && rank[h] > rank[health] {
			health = h
		}
	}
	return health
}

// apexState judges a root name only by what DNS answers for it, whoever serves the domain, and says so in one line. Right
// are the addresses of its target and of our edges: a provider's ALIAS looked the target up a while ago, when another set
// of our edges was in DNS. While nothing uses the root, what else stands there is the owner's business (their website), so
// only an answer that leads here is reported.
func apexState(r *Record, observed map[string]*observation, edges []string) {
	at := func(key string) observation {
		if o := observed[key]; o != nil {
			return *o
		}
		return observation{}
	}
	a, a6, cname := at(r.Name+" A"), at(r.Name+" AAAA"), at(r.Name+" CNAME")
	target, target6 := at(r.Value+" A"), at(r.Value+" AAAA")
	ours := map[string]bool{}
	for _, v := range slices.Concat(target.values, target6.values, edges) {
		ours[normalizeValue(v)] = true
	}
	found, stray := false, []string{}
	for _, v := range a.values {
		if ours[v] {
			found = true
		} else {
			stray = append(stray, v)
		}
	}
	// An AAAA record left from an earlier host sends IPv6 visitors there, however right the A record is. A missing one is
	// fine: those visitors come over IPv4.
	if !target6.unavailable {
		for _, v := range a6.values {
			if !ours[v] {
				stray = append(stray, v)
			}
		}
	}
	r.ObservedValues = append(append(r.ObservedValues, a.values...), a6.values...)
	asked := observed[r.Name+" A"] != nil
	unanswered := asked && (a.unavailable || cname.unavailable || target.unavailable)
	switch {
	case !asked || unanswered:
		r.Status = RecordPending
	case len(stray) > 0 || len(cname.values) > 0 && !found:
		r.Status = RecordWrongAddress
	case !found:
		r.Status = RecordMissing
	case len(cname.values) > 0:
		r.Status = RecordRootCNAME
	default:
		r.Status = RecordVerified
	}
	if !r.Required && r.Status != RecordVerified && r.Status != RecordRootCNAME {
		r.Status, unanswered = RecordNotChecked, false
	}
	switch {
	case r.Status == RecordVerified:
		r.ApexNote = r.Name + " is connected."
	case r.Status == RecordRootCNAME:
		r.ApexNote = fmt.Sprintf("%s has a plain CNAME at its root. It opens, but this breaks the domain's e-mail and other records: use ALIAS, ANAME or flattened CNAME instead, or use www.%s and forward %s to it.", r.Name, r.Name, r.Name)
	case r.Status == RecordWrongAddress && len(cname.values) > 0:
		r.ApexNote = fmt.Sprintf("DNS returns %s for this name. It needs ALIAS, ANAME or flattened CNAME to %s: change it at your DNS provider.", strings.Join(cname.values, ", "), r.Value)
	case r.Status == RecordWrongAddress && !found && isCloudflareProxy(stray):
		r.ApexNote = cloudflareProxyNote
	case r.Status == RecordWrongAddress:
		r.ApexNote = fmt.Sprintf("DNS returns %s for this name. It needs only the ALIAS, ANAME or flattened CNAME to %s: remove any A or AAAA record you added there.", strings.Join(stray, ", "), r.Value)
	case unanswered:
		r.ApexNote = "DNS did not answer our question, so this record is not checked yet. Nothing is wrong on your side; it is asked again."
	default:
		r.ApexNote = fmt.Sprintf("Add it as ALIAS, ANAME or flattened CNAME. If your DNS provider refuses this for @, use www.%s and forward %s to it, or move the domain's DNS to a provider that allows it.", r.Name, r.Name)
	}
}

func routingStatus(values []string, expected map[string]bool, wants []string) string {
	found := false
	for _, v := range values {
		if !expected[v] {
			return RecordWrongAddress
		}
		found = found || slices.Contains(wants, v)
	}
	if !found {
		return RecordMissing
	}
	return RecordVerified
}

func verificationStatus(row dbsqlc.WorkspaceDomain) string {
	if !row.DnsLastCheckedAt.Valid {
		return RecordPending
	}
	switch row.DnsFailureCode.String {
	case "dns_not_found":
		return RecordMissing
	case "wrong_record":
		return RecordWrongAddress
	case "":
		return RecordVerified
	default:
		return RecordPending
	}
}

func apexInUse(uses []Use, hostname string) bool {
	for _, u := range uses {
		if u.Hostname == hostname {
			return true
		}
	}
	return false
}
