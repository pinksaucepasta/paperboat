package hostinstall

import "errors"

// CleanUserHome removes Paperboat's files from the login user's home at uninstall, run as that user by
// `pb daemon __userdir home-cleanup`. P5 writes it (l9/p5); this stub lets P3's command compile and is removed at
// integration.
func CleanUserHome() error {
	return errors.New("hostinstall: home cleanup is not implemented yet (l9-p5)")
}
