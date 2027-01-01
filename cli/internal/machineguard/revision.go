//go:build linux || darwin || windows

package machineguard

// Revision orders machine guards across development builds, whose versions do not order: the guard is one per machine
// and shared by every OS user's install, so an install replaces it only with a higher revision. Bump it with any change
// to this package's code; TestGuardRevisionMatchesItsSource fails until you do.
const Revision = 88

// RevisionSourceSHA256 is the hash of this package's and privatedomain's code (non-test .go files except this one) that
// Revision describes. Update it together with Revision.
const RevisionSourceSHA256 = "613aa90c86942a7c6d122a7a67129c2f2db59d858fe4a4eeec7a61b6e78d62cf"
