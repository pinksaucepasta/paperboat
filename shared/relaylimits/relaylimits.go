// Package relaylimits holds the grant timings that the control plane and the relay both enforce.
package relaylimits

import "time"

// MaxGrantLifetime is the longest a relay grant lives (exp - iat). A grant is the right to open a NEW relay
// connection, and with the control plane down no fresh one arrives, so a short grant would end relayed
// paths in an outage. Revocation does not wait for it: the relay fences an endpoint below a minimum
// generation (derpquic Server.Revoke) and keeps the fence this long plus the clock skew.
const MaxGrantLifetime = 12 * time.Hour

// PoolHandoverGrace is how long a relay keeps an account's carriers after a pool change took the relay out of the
// account's pool: longer than the daemons' configuration refresh (about a minute idle), so they have moved to
// the new relays before the old ones close theirs (make-before-break).
const PoolHandoverGrace = 5 * time.Minute

// AccountWireOverhead is how much more than an account's plan speed (payload) a relay's budget lets through:
// the relay counts what it forwards, including QUIC headers, tags, ACKs and retransmissions, and cannot see
// inside the encrypted packets. A bulk flow's goodput is about 0.92-0.95 of the wire bytes.
const AccountWireOverhead = 1.06

// AccountStartMbit is what a relay that carries an account but sees none of its traffic is given of the account's speed: enough for a
// new flow's first packets and the account's control traffic, so the flow shows its demand and is given its share on the next
// observation (relayshare.Shares).
const AccountStartMbit = 0.064
