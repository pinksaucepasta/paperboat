package main

import "testing"

// Another account or session than the one the running daemon started with restarts it: the managed SSH identity
// (key file, agent, session) is bound at daemon start.
func TestSignInChangedRestartsTheDaemonForAnotherAccountOrSession(t *testing.T) {
	for _, test := range []struct {
		previousAccount, previousSession, account, session string
		want                                               bool
	}{
		{"acct_a", "s1", "acct_b", "s2", true},
		{"acct_a", "s1", "acct_a", "s2", true},
		{"acct_a", "s1", "acct_a", "s1", false},
	} {
		if got := signInChanged(test.previousAccount, test.previousSession, test.account, test.session); got != test.want {
			t.Fatalf("%+v: got %v", test, got)
		}
	}
}
