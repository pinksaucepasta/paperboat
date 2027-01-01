package privatedomain

import "time"

const (
	recheck = 12 * time.Hour  // how long a proof stands before it is made again
	Retry   = 5 * time.Minute // a domain's next check after a refusal, or when no answer came
	Grace   = 24 * time.Hour  // a proven domain is dropped by two refusals this far apart
)

// States of a private domain.
const (
	Ready    = "ready"
	Checking = "checking"
	Refused  = "refused" // DNS or the server says it is not this workspace's private domain
	Blocked  = "blocked" // the public DNS resolvers or the server could not be asked from this network
)

// Proof is what was learned about one private domain or one machine name under it. The caller holds its lock.
type Proof struct {
	Verified time.Time `json:"verified,omitzero"` // the last time every check agreed; zero: not to be used
	Refused  time.Time `json:"refused,omitzero"`  // the first refusal since Verified
	checked  time.Time
	blocked  bool
}

// Due reports whether the next check is wanted: retry after a refusal or no answer, else recheck after a proof.
func (p *Proof) Due(now time.Time, retry time.Duration) bool {
	if p.checked.IsZero() {
		return now.Sub(p.Verified) >= recheck
	}
	if p.Verified.IsZero() || p.blocked {
		return now.Sub(p.checked) >= retry
	}
	return now.Sub(p.checked) >= recheck
}

// Record applies one check. No answer (err) proves nothing and keeps the last one; a refusal ends a proof after grace.
func (p *Proof) Record(proven bool, err error, now time.Time, grace time.Duration) {
	p.checked, p.blocked = now, err != nil
	switch {
	case err != nil:
	case proven:
		p.Verified, p.Refused = now, time.Time{}
	case grace > 0 && !p.Verified.IsZero() && p.Refused.IsZero():
		p.Refused = now
	case now.Sub(p.Refused) >= grace:
		p.Verified, p.Refused = time.Time{}, time.Time{}
	}
}

func (p *Proof) State() string {
	switch {
	case !p.Verified.IsZero():
		return Ready
	case p.blocked:
		return Blocked
	case p.checked.IsZero():
		return Checking
	}
	return Refused
}
