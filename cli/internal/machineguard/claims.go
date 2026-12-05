package machineguard

import (
	"errors"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// claimHold is how long a released address stays reserved for its previous (uid, account, machine) before
// any other claimant may get it (PLAN 3b multi-account hosts 1).
const claimHold = 7 * 24 * time.Hour

var errClaimsExhausted = listenerRefusal{reason: "no free local machine address on this computer"}

// claimKey names one machine of one account for one OS user incarnation.
type claimKey struct {
	UID, Account, Machine string
}

func (k claimKey) String() string {
	return k.UID + "\x00" + k.Account + "\x00" + k.Machine
}

func parseClaimKey(value string) (claimKey, bool) {
	parts := strings.Split(value, "\x00")
	if len(parts) != 3 || parts[0] == "" {
		return claimKey{}, false
	}
	return claimKey{UID: parts[0], Account: parts[1], Machine: parts[2]}, parts[1] != "" && parts[2] != ""
}

type claim struct {
	IP string `json:"ip"`
	// HeldUntil is set while the claim is released: the address stays reserved for this key until then.
	HeldUntil time.Time `json:"held_until,omitempty"`
}

// claimBook is the guard's address claims: one address per (uid, account, machine), persisted, so a user keeps
// the same local address for a machine on this host. Claims outlive listeners; they end only when released and
// held for claimHold.
type claimBook struct {
	Claims map[string]claim `json:"claims"`
	// bound reports whether a listener is bound at an address (registry lock held); nil: assume it is.
	bound func(ip string) bool `json:"-"`
	// byIP, holders, owned and nextExpiry index Claims so one acquire is O(1), not a walk of every claim; built on
	// first use, kept by put and drop. holders counts claims per address (a hand-edited journal may repeat one).
	byIP       map[string]string
	holders    map[string]int
	owned      map[string]int
	nextExpiry time.Time
}

func newClaimBook() *claimBook { return &claimBook{Claims: map[string]claim{}} }

func (b *claimBook) isBound(ip string) bool { return b.bound == nil || b.bound(ip) }

func (b *claimBook) holder(ip string) (string, bool) {
	b.indexed()
	key, ok := b.byIP[ip]
	return key, ok
}

func (b *claimBook) indexed() {
	if b.byIP != nil {
		return
	}
	b.byIP, b.holders, b.owned = map[string]string{}, map[string]int{}, map[string]int{}
	for name, value := range b.Claims {
		b.index(name, value)
	}
}

func (b *claimBook) index(name string, value claim) {
	b.byIP[value.IP] = name
	b.holders[value.IP]++
	if key, ok := parseClaimKey(name); ok {
		b.owned[key.UID]++
	}
	if !value.HeldUntil.IsZero() && (b.nextExpiry.IsZero() || value.HeldUntil.Before(b.nextExpiry)) {
		b.nextExpiry = value.HeldUntil
	}
}

func (b *claimBook) put(name string, value claim) {
	b.drop(name)
	b.Claims[name] = value
	b.index(name, value)
}

func (b *claimBook) drop(name string) {
	b.indexed()
	value, ok := b.Claims[name]
	if !ok {
		return
	}
	delete(b.Claims, name)
	if key, ok := parseClaimKey(name); ok {
		if b.owned[key.UID]--; b.owned[key.UID] == 0 {
			delete(b.owned, key.UID)
		}
	}
	if b.holders[value.IP]--; b.holders[value.IP] == 0 {
		delete(b.holders, value.IP)
		delete(b.byIP, value.IP)
	} else if b.byIP[value.IP] == name {
		for other, rest := range b.Claims { // only for a repeated address
			if rest.IP == value.IP {
				b.byIP[value.IP] = other
				break
			}
		}
	}
}

// assign returns the address of key: its existing claim (reactivated if held), else the preferred address if
// nobody holds it (or only a released claim of the same uid and account), else the lowest free address.
func (b *claimBook) assign(key claimKey, preferred netip.Addr, now time.Time) (string, error) {
	b.expire(now)
	want := preferred.String()
	// The server gives each machine of an account one address; another record's claim of the same user and
	// account at that address (a removed or re-paired machine record) yields it once released or once nothing is
	// bound there, so the machine is reachable where pb shows it. pb reset re-pairs at once: the new record can
	// arrive before the inventory that releases the old one (device check 1127: .35 while pb showed .29).
	if name, held := b.holder(want); held && name != key.String() {
		if other, ok := parseClaimKey(name); ok && other.UID == key.UID && other.Account == key.Account &&
			(b.Claims[name].HeldUntil.After(now) || !b.isBound(want)) {
			b.drop(name)
		}
	}
	if existing, ok := b.Claims[key.String()]; ok {
		// A claim that took another address moves to the server's once that is free and nothing is bound at
		// either (a daemon restart re-acquires every listener).
		if _, held := b.holder(want); existing.IP != want && !held && validClaimAddress(preferred) && !b.isBound(existing.IP) && !b.isBound(want) {
			existing.IP = want
		}
		existing.HeldUntil = time.Time{}
		b.put(key.String(), existing)
		return existing.IP, nil
	}
	if b.owned[key.UID] >= maxUserClaims || len(b.Claims) >= maxHostClaims {
		return "", errClaimsExhausted
	}
	if _, held := b.holder(want); !held && validClaimAddress(preferred) {
		b.put(key.String(), claim{IP: want})
		return want, nil
	}
	for x := 0; x < 256; x++ {
		for y := 1; y < 255; y++ {
			candidate := netip.AddrFrom4([4]byte{127, 100, byte(x), byte(y)})
			if validClaimAddress(candidate) && b.holders[candidate.String()] == 0 {
				b.put(key.String(), claim{IP: candidate.String()})
				return candidate.String(), nil
			}
		}
	}
	return "", errClaimsExhausted
}

// releaseAbsent holds every active claim of (uid, account) whose machine is not in present. The caller sends
// present only from a complete, verified configuration; an empty set while claims exist is refused.
func (b *claimBook) releaseAbsent(uid, account string, present map[string]bool, now time.Time) error {
	if uid == "" || account == "" {
		return errors.New("claims need an OS user and an account")
	}
	if len(present) == 0 {
		for name, value := range b.Claims {
			if key, ok := parseClaimKey(name); ok && key.UID == uid && key.Account == account && value.HeldUntil.IsZero() {
				return errors.New("an empty machine set would release every claim; refused (offline until revoked)")
			}
		}
	}
	for name, value := range b.Claims {
		key, ok := parseClaimKey(name)
		if !ok || key.UID != uid || key.Account != account || present[key.Machine] || !value.HeldUntil.IsZero() {
			continue
		}
		value.HeldUntil = now.Add(claimHold)
		b.put(name, value)
	}
	return nil
}

// expire drops claims whose hold has ended; it walks the claims only once the earliest hold has ended.
func (b *claimBook) expire(now time.Time) {
	b.indexed()
	if b.nextExpiry.IsZero() || now.Before(b.nextExpiry) {
		return
	}
	b.nextExpiry = time.Time{}
	for name, value := range b.Claims {
		switch {
		case value.HeldUntil.IsZero():
		case !now.Before(value.HeldUntil):
			b.drop(name)
		case b.nextExpiry.IsZero() || value.HeldUntil.Before(b.nextExpiry):
			b.nextExpiry = value.HeldUntil
		}
	}
}

// addresses lists the claimed addresses of uid, sorted, for status and tests.
func (b *claimBook) addresses(uid string) []string {
	var out []string
	for name, value := range b.Claims {
		if key, ok := parseClaimKey(name); ok && key.UID == uid {
			out = append(out, value.IP)
		}
	}
	sort.Strings(out)
	return out
}

func validClaimAddress(address netip.Addr) bool {
	if !address.Is4() {
		return false
	}
	b := address.As4()
	return b[0] == 127 && b[1] == 100 && b[3] > 0 && b[3] < 255 && address.String() != splitdns.BrowserGatewayIP
}
