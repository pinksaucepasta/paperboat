// Package accessrules keeps an owner's IP allow and deny lists for one tunnel (edge abuse
// plan 3.5), the only visitor control an owner sets. Edges get them in the ingress snapshot and refuse
// a client address that a deny entry matches, or that no allow entry matches when allow is not empty,
// before any request reaches the origin. Prior art: ngrok's restrict-ips action (allow/deny CIDRs).
package accessrules

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"net/netip"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
)

var (
	ErrInvalid  = errors.New("The IP rules are not valid.")
	ErrNotFound = errors.New("resource not found")
	// ErrEnded: the tunnel is over, so nothing about it changes.
	ErrEnded = errors.New("this tunnel has ended")
)

// MaxEntries bounds each list (limits.Limits.IPRuleEntries).
func MaxEntries() int { return limits.Teams().IPRuleEntries }

// Rules are CIDRs (a bare address means that one address).
type Rules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// Normalize parses every entry, writes it as its masked prefix, drops duplicates and sorts each list.
func Normalize(r Rules) (Rules, error) {
	allow, err := normalizeList("allow", r.Allow)
	if err != nil {
		return Rules{}, err
	}
	deny, err := normalizeList("deny", r.Deny)
	if err != nil {
		return Rules{}, err
	}
	return Rules{Allow: allow, Deny: deny}, nil
}

// invalidError is a rule the owner can fix; its text is the sentence the console shows.
type invalidError struct{ message string }

func (e invalidError) Error() string        { return e.message }
func (e invalidError) Is(target error) bool { return target == ErrInvalid }

func invalidRules(message string) error { return invalidError{message: message} }

func normalizeList(name string, entries []string) ([]string, error) {
	if len(entries) > MaxEntries() {
		return nil, invalidRules(fmt.Sprintf("The %s list has more than %d entries.", name, MaxEntries()))
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		prefix, err := ParsePrefix(entry)
		if err != nil {
			return nil, invalidRules(fmt.Sprintf("The %s entry %q is not an IP address or CIDR.", name, entry))
		}
		// An allow list of /0 admits one address family only, so it never means "allow everyone"; leave the list empty for that.
		if name == "allow" && prefix.Bits() == 0 {
			return nil, invalidRules(fmt.Sprintf("The allow entry %q matches every address of its family. Remove the allow list to allow everyone.", entry))
		}
		if s := prefix.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ParsePrefix reads a CIDR or a bare address as its masked prefix; IPv4-mapped IPv6 becomes IPv4.
func ParsePrefix(entry string) (netip.Prefix, error) {
	entry = strings.TrimSpace(entry)
	if !strings.Contains(entry, "/") {
		addr, err := netip.ParseAddr(entry)
		if err != nil || addr.Zone() != "" {
			return netip.Prefix{}, ErrInvalid
		}
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(entry)
	if err != nil {
		return netip.Prefix{}, err
	}
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix.Masked(), nil
}

// Notes says what lists that name only one kind of address do to a visitor who arrives over the other: links answer on
// both, and one visitor often has both. r is normalized.
func (r Rules) Notes() []string {
	notes := []string{}
	allow4, allow6 := families(r.Allow)
	deny4, deny6 := families(r.Deny)
	switch {
	case allow4 && !allow6:
		notes = append(notes, "Visitors who arrive over IPv6 are refused.")
	case allow6 && !allow4:
		notes = append(notes, "Visitors who arrive over IPv4 are refused.")
	}
	open := !allow4 && !allow6 // with an allow list, a family it does not name is refused anyway
	switch {
	case deny4 && !deny6 && (open || allow6):
		notes = append(notes, "The deny list does not stop the same visitor over IPv6.")
	case deny6 && !deny4 && (open || allow4):
		notes = append(notes, "The deny list does not stop the same visitor over IPv4.")
	}
	return notes
}

func families(entries []string) (v4, v6 bool) {
	for _, entry := range entries {
		if strings.Contains(entry, ":") {
			v6 = true
		} else {
			v4 = true
		}
	}
	return v4, v6
}

// Store reads and writes the rules; callers authorize the actor's scope first (API token scopes).
type Store struct{ db *db.DB }

func New(store *db.DB) *Store { return &Store{db: store} }

// authorizeTx admits an actor who may manage the tunnel, the same rule the tunnel management paths use (owner, team
// managers, machine capability).
func (s *Store) authorizeTx(ctx context.Context, tx *db.Tx, actor, kind, id string) error {
	if kind != "tunnel" {
		return ErrInvalid
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.tunnel_management_allowed($1,$2)`, actor, id).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrNotFound
	}
	return nil
}

// Get returns the resource's rules (empty lists when none are set).
func (s *Store) Get(ctx context.Context, actor, kind, id string) (Rules, error) {
	rules := Rules{Allow: []string{}, Deny: []string{}}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := s.authorizeTx(ctx, tx, actor, kind, id); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT allow_cidrs,deny_cidrs FROM access_ip_rules WHERE resource_kind=$1 AND resource_id=$2`, kind, id).Scan(&rules.Allow, &rules.Deny)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return rules, err
}

// Put replaces the resource's rules; empty lists remove them.
func (s *Store) Put(ctx context.Context, actor, kind, id string, rules Rules) (Rules, error) {
	rules, err := Normalize(rules)
	if err != nil {
		return Rules{}, err
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := s.authorizeTx(ctx, tx, actor, kind, id); err != nil {
			return err
		}
		var ended bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnels t WHERE t.id=$1 AND `+endpoints.EndedTunnel+`)`, id).Scan(&ended); err != nil {
			return err
		}
		if ended {
			return ErrEnded
		}
		var allowed, blocked []string
		err := tx.QueryRow(ctx, `SELECT allow_cidrs,deny_cidrs FROM access_ip_rules WHERE resource_kind=$1 AND resource_id=$2 FOR UPDATE`, kind, id).Scan(&allowed, &blocked)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		changes := audit.Changed(audit.Change{Field: "allowed_addresses", Before: strings.Join(allowed, ", "), After: strings.Join(rules.Allow, ", ")},
			audit.Change{Field: "blocked_addresses", Before: strings.Join(blocked, ", "), After: strings.Join(rules.Deny, ", ")})
		if len(changes) == 0 {
			return nil
		}
		if err := audit.NewWriter(s.db).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "tunnel.access_changed",
			ResourceType: "tunnel", ResourceID: id, Changes: changes, Metadata: map[string]any{"ip_rules": len(rules.Allow) + len(rules.Deny)}}); err != nil {
			return err
		}
		if len(rules.Allow) == 0 && len(rules.Deny) == 0 {
			_, err := tx.Exec(ctx, `DELETE FROM access_ip_rules WHERE resource_kind=$1 AND resource_id=$2`, kind, id)
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO access_ip_rules(resource_kind,resource_id,allow_cidrs,deny_cidrs,updated_by) VALUES($1,$2,$3,$4,$5)
ON CONFLICT (resource_kind,resource_id) DO UPDATE SET allow_cidrs=excluded.allow_cidrs,deny_cidrs=excluded.deny_cidrs,updated_by=excluded.updated_by,updated_at=now()`, kind, id, rules.Allow, rules.Deny, actor)
		return err
	})
	if err != nil {
		return Rules{}, err
	}
	return rules, nil
}
