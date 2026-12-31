// Package signinrules is what an admin of a server with its own accounts decides about signing in: who may make an account,
// which team new people join, who makes teams, the ways to sign in, how long a sign-in lasts, and from which addresses.
// It is one row of installation_settings. The hosted service has no such row, so everything it reads there is Default.
//
// Prior art: appwrite (addresses and domains in one list), coder coderd/userauth.go (domains match exactly), grafana
// conf/defaults.ini (allow_sign_up and allow_org_create are off on a fresh install).
package signinrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/mail"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

const (
	setting = "sign_in"

	RegistrationsOff      = "off"
	RegistrationsList     = "list"
	RegistrationsEveryone = "everyone"

	TeamsByAdmins   = "admins"
	TeamsByEveryone = "everyone"

	maxEntries = 200

	// PasswordOnly is a condition on users u: they sign in with a password and have no other way. A provider whose addresses
	// the admin trusts counts for a confirmed address, because it connects itself at the first sign-in.
	PasswordOnly = `u.status='active' AND EXISTS(SELECT 1 FROM paperboat.user_credentials c WHERE c.user_id=u.id AND c.password_hash IS NOT NULL)
 AND NOT EXISTS(SELECT 1 FROM paperboat.sign_in_providers p WHERE p.enabled AND (u.email_verified AND p.trusts_email
  OR EXISTS(SELECT 1 FROM paperboat.user_identities i WHERE i.user_id=u.id AND i.provider='oidc:'||p.id)))`
)

var (
	// ErrInvalid is a rule that cannot be read; its text names the entry.
	ErrInvalid = errors.New("invalid sign-in rule")
	// ErrEveryone is a list of ranges that together cover the whole internet.
	ErrEveryone = errors.New("the range covers every address")
	// ErrAddress: this address may not sign in.
	ErrAddress = errors.New("sign-in is not allowed from this address")
)

type Rules struct {
	Registrations string `json:"registrations"`
	// RegistrationList holds addresses (lisa@example.com), domains (*@company.com) and IP ranges; one match is enough.
	RegistrationList []string `json:"registration_list"`
	// AutomaticApproval: who makes an account by themselves is in at once. Off, the zero value, they wait for an admin.
	AutomaticApproval    bool   `json:"automatic_approval"`
	JoinTeamID           string `json:"join_team_id,omitempty"`
	TeamCreation         string `json:"team_creation"`
	Password             bool   `json:"password"`
	SecondFactorRequired bool   `json:"second_factor_required"`
	SessionDays          int    `json:"session_days"`
	// SignInRanges and AdminRanges are IP ranges; empty: everywhere.
	SignInRanges []string `json:"sign_in_ranges"`
	AdminRanges  []string `json:"admin_ranges"`
}

// Default is a fresh server: only invited people, an admin lets in whoever else could come, no team by itself, only admins make teams, 30 days, from everywhere.
func Default() Rules {
	return Rules{Registrations: RegistrationsOff, RegistrationList: []string{}, TeamCreation: TeamsByAdmins, Password: true, SessionDays: 30,
		SignInRanges: []string{}, AdminRanges: []string{}}
}

// Lifetime is how long a sign-in lasts, counted from the sign-in and not from its last use.
func (r Rules) Lifetime() time.Duration { return time.Duration(r.SessionDays) * 24 * time.Hour }

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Read returns the rules in force. An unreadable row is an error, never the defaults.
func Read(ctx context.Context, q queryer) (Rules, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT value FROM paperboat.installation_settings WHERE name=$1`, setting).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Default(), nil
	}
	if err != nil {
		return Rules{}, fmt.Errorf("read the sign-in rules: %w", err)
	}
	r := Default()
	if err = json.Unmarshal(raw, &r); err == nil {
		r, err = r.Clean()
	}
	if err != nil {
		return Rules{}, fmt.Errorf("read the sign-in rules: %w", err)
	}
	return r, nil
}

// Store writes r, which Clean returned.
func Store(ctx context.Context, tx queryer, r Rules, by string) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var name string
	return tx.QueryRow(ctx, `INSERT INTO paperboat.installation_settings(name,value,updated_by) VALUES($1,$2,$3)
 ON CONFLICT (name) DO UPDATE SET value=EXCLUDED.value,updated_at=now(),updated_by=EXCLUDED.updated_by RETURNING name`, setting, raw, by).Scan(&name)
}

// Clean checks r and writes its entries in one form: lower case, ranges masked, each once.
func (r Rules) Clean() (Rules, error) {
	if !slices.Contains([]string{RegistrationsOff, RegistrationsList, RegistrationsEveryone}, r.Registrations) ||
		!slices.Contains([]string{TeamsByAdmins, TeamsByEveryone}, r.TeamCreation) || !slices.Contains([]int{1, 7, 30}, r.SessionDays) || len(r.JoinTeamID) > 128 {
		return Rules{}, fmt.Errorf("%w: use the documented choices", ErrInvalid)
	}
	list := []string{}
	var ranges []netip.Prefix
	for _, entry := range r.RegistrationList {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if !strings.Contains(entry, "@") {
			prefix, err := parseRange(entry)
			if err != nil {
				return Rules{}, err
			}
			ranges, entry = append(ranges, prefix), prefix.String()
		} else if domain, ok := strings.CutPrefix(entry, "*@"); ok {
			if !validAddress("x@" + domain) {
				return Rules{}, fmt.Errorf("%w: %q is not a domain such as *@company.com", ErrInvalid, clip(entry))
			}
		} else if !validAddress(entry) || strings.Contains(entry, "*") {
			return Rules{}, fmt.Errorf("%w: %q is not an address such as lisa@example.com", ErrInvalid, clip(entry))
		}
		if !slices.Contains(list, entry) {
			list = append(list, entry)
		}
	}
	if coversEveryone(ranges) {
		return Rules{}, ErrEveryone
	}
	r.RegistrationList = list
	for _, field := range []*[]string{&r.SignInRanges, &r.AdminRanges} {
		clean := []string{}
		var parsed []netip.Prefix
		for _, entry := range *field {
			prefix, err := parseRange(strings.TrimSpace(entry))
			if err != nil {
				return Rules{}, err
			}
			parsed = append(parsed, prefix)
			if s := prefix.String(); !slices.Contains(clean, s) {
				clean = append(clean, s)
			}
		}
		if coversEveryone(parsed) {
			return Rules{}, ErrEveryone
		}
		*field = clean
	}
	if max(len(r.RegistrationList), len(r.SignInRanges), len(r.AdminRanges)) > maxEntries {
		return Rules{}, fmt.Errorf("%w: a list holds at most %d entries", ErrInvalid, maxEntries)
	}
	return r, nil
}

func clip(s string) string { return s[:min(len(s), 80)] }

func validAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s && len(s) <= 254
}

func parseRange(entry string) (netip.Prefix, error) {
	prefix, err := accessrules.ParsePrefix(entry)
	if err != nil || !prefix.IsValid() {
		return netip.Prefix{}, fmt.Errorf("%w: %q is not an address or a range such as 203.0.113.0/24", ErrInvalid, clip(entry))
	}
	return prefix, nil
}

// coversEveryone says whether the ranges together are all of IPv4 or all of IPv6, also in pieces.
func coversEveryone(ranges []netip.Prefix) bool {
	var share [2]float64
	for i, p := range ranges {
		counted := slices.ContainsFunc(ranges[:i], func(o netip.Prefix) bool { return o == p }) ||
			slices.ContainsFunc(ranges, func(o netip.Prefix) bool { return o.Bits() < p.Bits() && o.Contains(p.Addr()) })
		if counted {
			continue
		}
		family := 0
		if p.Addr().Is6() {
			family = 1
		}
		share[family] += math.Ldexp(1, -p.Bits())
	}
	return share[0] >= 1 || share[1] >= 1
}

// matches says whether address is in one of the ranges. An address nobody can read is in none.
func matches(ranges []string, address string) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	ip = ip.Unmap().WithZone("")
	return slices.ContainsFunc(ranges, func(entry string) bool {
		prefix, err := netip.ParsePrefix(entry)
		return err == nil && prefix.Contains(ip)
	})
}

// SignInFrom says whether people may sign in from the address, AdminFrom whether the admin panel answers to it.
func (r Rules) SignInFrom(address string) bool {
	return len(r.SignInRanges) == 0 || matches(r.SignInRanges, address)
}

func (r Rules) AdminFrom(address string) bool {
	return len(r.AdminRanges) == 0 || matches(r.AdminRanges, address)
}

// MayRegister says whether this address may make an account. An entry with an address or a domain counts only when the
// address is confirmed (proven) or will be before the account is made.
func (r Rules) MayRegister(email string, proven bool, address string) bool {
	switch r.Registrations {
	case RegistrationsEveryone:
		return true
	case RegistrationsList:
		email = strings.ToLower(strings.TrimSpace(email))
		_, domain, _ := strings.Cut(email, "@")
		byAddress := slices.Contains(r.RegistrationList, email) || domain != "" && slices.Contains(r.RegistrationList, "*@"+domain)
		return proven && byAddress || matches(r.RegistrationList, address)
	}
	return false
}

// CheckAddress refuses a sign-in, or a new token, from where people may not sign in. The address is the one the server
// derived behind its own proxy setting (audit.ClientFrom), never a header.
func CheckAddress(ctx context.Context, q queryer) error {
	r, err := Read(ctx, q)
	if err != nil {
		return err
	}
	if !r.SignInFrom(audit.ClientFrom(ctx).IP) {
		return ErrAddress
	}
	return nil
}
