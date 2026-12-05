//go:build e2etest

// Package tufroot, e2e build: the end-to-end suite signs its own release channel with a throwaway root and links
// it in (-X ...tufroot.e2eRoot=<base64 root.json>). Release builds never set the e2etest tag
// (TestReleaseBuildsNeverSetE2ETestTag); without it this file and its variable do not exist, so an -X is ignored.
package tufroot

import "encoding/base64"

var e2eRoot string

// TrustedRoot is the linked test root; every TUF check runs unchanged against it.
var TrustedRoot = func() []byte {
	root, err := base64.StdEncoding.DecodeString(e2eRoot)
	if err != nil || len(root) == 0 {
		panic("e2etest build without a linked TUF root (-X tufroot.e2eRoot)")
	}
	return root
}()
