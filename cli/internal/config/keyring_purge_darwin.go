//go:build darwin

package config

import (
	"errors"

	"github.com/zalando/go-keyring"
)

func purgeCredentialStore() error {
	_, err := boundedKeychain(func() (struct{}, error) { return struct{}{}, keyring.DeleteAll(keyringService) })
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
