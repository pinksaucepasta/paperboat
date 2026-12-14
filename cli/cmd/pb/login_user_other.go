//go:build !windows

package main

// refuseOtherElevatedAccount is Windows-only: root on Unix continues as the login user (statedir.BecomeLoginUser).
func refuseOtherElevatedAccount([]string) error { return nil }
