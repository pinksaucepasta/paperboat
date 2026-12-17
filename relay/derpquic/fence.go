package derpquic

import (
	"reflect"
	"time"
)

// A fence is retained only while its signed authority is continuously compatible.
// Revoke and incompatible renewals replace the record, permanently fencing old leases.
// A high-water mark must outlive every older signed grant, even when its own
// grant expires sooner. Retention never extends that grant's authority.
type grantFence struct {
	Grant
	retainUntil int64
}

func newGrantFence(g Grant, now time.Time) *grantFence {
	return &grantFence{Grant: g, retainUntil: now.Add(MaxGrantLifetime + MaxClockSkew).Unix()}
}

func grantID(g Grant) string { return g.AccountID + "\x00" + g.EndpointID }
func sameGrantAuthority(a, b Grant) bool {
	now := time.Now().Unix()
	normalize := func(g Grant) Grant {
		g.IssuedAt = 0
		g.ExpiresAt = 0
		g.Generation = 0
		g.signedHash = [32]byte{}
		g.index = nil // derived from the memberships compared below
		// Memberships are re-stamped with each grant's expiry: a renewal of the same ones is the same authority, so
		// it keeps the fence and its pairs instead of closing them every renewal.
		memberships := make([]Scope, 0, len(g.Memberships))
		for _, m := range g.Memberships {
			if m.ExpiresAt > now {
				m.ExpiresAt = 0
				memberships = append(memberships, m)
			}
		}
		g.Memberships = memberships
		return g
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}
