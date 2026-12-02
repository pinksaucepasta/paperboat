package main

import "testing"

// A certificate dialog that was cancelled, denied or left for its 2 minutes leaves install complete; every surface
// (install summary, pairing, pb status, pb doctor) says so in the same words.
func TestBrowserTrustPendingMessageNamesTheDomainAndTheRetry(t *testing.T) {
	for _, c := range []struct{ goos, domain, want string }{
		{"darwin", "ppr.boats", "Browser HTTPS for *.ppr.boats isn't set up: the certificate wasn't approved. Everything else works. To enable it, run `pb install` again while at this Mac and approve the prompt."},
		{"windows", "ppr.boats", "Browser HTTPS for *.ppr.boats isn't set up: the certificate wasn't approved. Everything else works. To enable it, run `pb install` again and approve the Windows certificate prompt."},
		{"linux", "", "Browser HTTPS isn't set up: the certificate wasn't approved. Everything else works. To enable it, run `pb install` again and approve the certificate prompt."},
	} {
		if got := browserTrustPendingMessage(c.goos, c.domain); got != c.want {
			t.Errorf("%s: got %q\nwant %q", c.goos, got, c.want)
		}
	}
}
