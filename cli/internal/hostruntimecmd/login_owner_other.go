//go:build !windows

package hostruntimecmd

// LoginOwnerArguments: only a Windows pairing asks an administrator to confirm the account managed SSH trusts.
func LoginOwnerArguments(string) []string { return nil }
