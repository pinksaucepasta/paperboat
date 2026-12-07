//go:build linux || darwin

package main

// updateRunsAsOperator makes `sudo pb update` on Linux act for the account the install runs as: the request it sends
// names the account running it, and one built for root was refused ("invalid privileged installation request").
// macOS already acts for the user who ran sudo (macRootRunsAsSudoUser).
func updateRunsAsOperator(platform string) error {
	if platform != "linux" || operatorEUID() != 0 {
		return nil
	}
	operator, installed, err := findInstalledOperator()
	if !installed || err != nil || operator.uid == 0 {
		return nil
	}
	return runAsOperator(operator)
}
