//go:build windows

package statedir

// BecomeLoginUser does nothing on Windows: switching accounts needs the login user's credentials. An elevated
// administrator of another account is refused before it touches user\ (cmd/pb refuseOtherElevatedAccount), and the
// login user's own elevated token already is that account.
func BecomeLoginUser() error { return nil }

// StartAsLoginUser is Unix's: a Windows child gets its account's token.
func StartAsLoginUser() error { return nil }
