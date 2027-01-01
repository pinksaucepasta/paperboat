//go:build linux || darwin || windows

package machineguard

// Revision orders machine guards across development builds, whose versions do not order: the guard is one per machine
// and shared by every OS user's install, so an install replaces it only with a higher revision. Bump it with any change
// to this package's code; TestGuardRevisionMatchesItsSource fails until you do.
const Revision = 90

// RevisionSourceSHA256 is the hash of this package's and privatedomain's code (non-test .go files except this one) that
// Revision describes. Update it together with Revision.
const RevisionSourceSHA256 = "f41d5a119dcd9bb898a5d8a302f911446335ebb289d84409f41b623fe56841cd"
