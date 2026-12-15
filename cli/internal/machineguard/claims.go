package machineguard

import (
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

// claimHold is how long a released address stays reserved for its previous (uid, account, machine) before
// any other claimant may get it (PLAN 3b multi-account hosts 1).
const claimHold = 7 * 24 * time.Hour

var errClaimsExhausted = listenerRefusal{reason: "no free local machine address on this computer"}
var errServiceClaimsExhausted = listenerRefusal{reason: "no free local service address on this computer, or this OS user holds the most it may"}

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
	// service makes this the book of published LAN services: addresses in the /17, its own bounds (serviceBook).
	service bool `json:"-"`
}

// serviceBook is the claim book of published LAN services: one address in 127.100.128.0/17 per (uid, account,
// service), the key's Machine field holding the service id. Same hold and preferred-address rules as machines.
func serviceBook(claims map[string]claim, bound func(string) bool) *claimBook {
	return &claimBook{Claims: claims, bound: bound, service: true}
}

func (b *claimBook) admits(address netip.Addr) bool {
	if b.service {
		return validServiceAddress(address)
	}
	return validClaimAddress(address)
}

func (b *claimBook) limits() (user, host int, exhausted error) {
	if b.service {
		return maxUserServiceClaims, maxHostServiceClaims, errServiceClaimsExhausted
	}
	return maxUserClaims, maxHostClaims, errClaimsExhausted
}

func (b *claimBook) isBound(ip string) bool { return b.bound == nil || b.bound(ip) }

func (b *claimBook) holder(ip string) (string, bool) {
	for key, value := range b.Claims {
		if value.IP == ip {
			return key, true
		}
	}
	return "", false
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
			delete(b.Claims, name)
		}
	}
	if existing, ok := b.Claims[key.String()]; ok {
		// A claim that took another address moves to the server's once that is free and nothing is bound at
		// either (a daemon restart re-acquires every listener).
		if _, held := b.holder(want); existing.IP != want && !held && b.admits(preferred) && !b.isBound(existing.IP) && !b.isBound(want) {
			existing.IP = want
		}
		existing.HeldUntil = time.Time{}
		b.Claims[key.String()] = existing
		return existing.IP, nil
	}
	owned := 0
	for name := range b.Claims {
		if other, ok := parseClaimKey(name); ok && other.UID == key.UID {
			owned++
		}
	}
	userLimit, hostLimit, exhausted := b.limits()
	if owned >= userLimit || len(b.Claims) >= hostLimit {
		return "", exhausted
	}
	if _, held := b.holder(want); !held && b.admits(preferred) {
		b.Claims[key.String()] = claim{IP: want}
		return want, nil
	}
	used := make(map[string]bool, len(b.Claims))
	for _, value := range b.Claims {
		used[value.IP] = true
	}
	for x := 0; x < 256; x++ {
		for y := 1; y < 255; y++ {
			candidate := netip.AddrFrom4([4]byte{127, 100, byte(x), byte(y)})
			if b.admits(candidate) && !used[candidate.String()] {
				b.Claims[key.String()] = claim{IP: candidate.String()}
				return candidate.String(), nil
			}
		}
	}
	return "", exhausted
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
		b.Claims[name] = value
	}
	return nil
}

// expire drops claims whose hold has ended.
func (b *claimBook) expire(now time.Time) {
	for name, value := range b.Claims {
		if !value.HeldUntil.IsZero() && !now.Before(value.HeldUntil) {
			delete(b.Claims, name)
		}
	}
}

func validClaimAddress(address netip.Addr) bool {
	return machineloopback.MachineHost(address) && address.As4()[0] == 127 && address.As4()[1] == 100
}

func validServiceAddress(address netip.Addr) bool {
	return machineloopback.ServiceHost(address) && address.As4()[0] == 127 && address.As4()[1] == 100
}
