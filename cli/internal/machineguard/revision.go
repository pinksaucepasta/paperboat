//go:build linux || darwin || windows

package machineguard

// Revision orders machine guards across development builds, whose versions do not order: the guard is one per machine
// and shared by every OS user's install, so an install replaces it only with a higher revision. Bump it with any change
// to this package's code; TestGuardRevisionMatchesItsSource fails until you do.
const Revision = 96

// RevisionSourceSHA256 is the hash of this package's and privatedomain's code (non-test .go files except this one) that
// Revision describes. Update it together with Revision.
const RevisionSourceSHA256 = "ef3795d01de2f6ad19f8f1f1d4ab48acb6f82d6b678a16fa4d0ce76d483a7c52"
