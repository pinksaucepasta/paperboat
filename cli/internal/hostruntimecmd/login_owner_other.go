//go:build !windows

package hostruntimecmd

// LoginOwnerArguments returns nothing here: only a Windows pairing asks an administrator to confirm the account managed SSH trusts.
func LoginOwnerArguments(string) []string { return nil }
