package datacarrier

import (
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// supersededBy returns the admissions of prior and held that next replaces with a newer attachment of the
// same machine and route. Each stays up to runtimewire.DrainLimit so the old worker's carrier finishes
// what it holds (a browser terminal) and takes no new work; its own expiry does not end it, the successor
// proves the machine still holds the route. A route next drops, moves to another machine or names with an
// older generation is a withdrawal and ends at once.
func supersededBy(prior, held, next map[string]ExpectedAdmission, now time.Time) map[string]ExpectedAdmission {
	successors := make(map[string]ExpectedAdmission, len(next))
	for _, admission := range next {
		successors[admission.RouteID] = admission
	}
	out := map[string]ExpectedAdmission{}
	keep := func(key string, old ExpectedAdmission, fresh bool) {
		successor, ok := successors[old.RouteID]
		if !ok || !old.Admitted ||
			successor.Identity == old.Identity || successor.Identity.AccountID != old.Identity.AccountID ||
			successor.Identity.HostID != old.Identity.HostID || successor.Hostname != old.Hostname ||
			successor.AttachmentGeneration <= old.AttachmentGeneration {
			return
		}
		if fresh {
			old.ExpiresAt = now.Add(runtimewire.DrainLimit)
		}
		if now.Before(old.ExpiresAt) {
			out[key] = old
		}
	}
	for key, old := range held {
		keep(key, old, false)
	}
	for key, old := range prior {
		if current, ok := next[key]; ok && current.Identity == old.Identity {
			continue
		}
		// Keyed by session too: the newer admission shares the operation and route key.
		keep(key+"\x00"+old.Identity.SessionID, old, true)
	}
	return out
}

// Superseded reports whether identity's carrier may still serve routeID under a superseded
// admission (see supersededBy): its route stays attached until the newer carrier attaches it.
func (r *ExpectedAdmissionRegistry) Superseded(identity Identity, routeID string, now time.Time) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, admission := range r.supersededByIdentity[identity] {
		if admission.RouteID == routeID && now.Before(admission.ExpiresAt) {
			return true
		}
	}
	return false
}

// runtimeRoute reports whether the admission is an agent's runtime route (browser terminals ride it).
func (a ExpectedAdmission) runtimeRoute() bool {
	return a.Schema == runtimewire.Schema && a.RouteKind == runtimewire.RouteKind
}
