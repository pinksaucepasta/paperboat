package config

import (
	"errors"
	"os"
	"path/filepath"
)

// browserLoginRef names the pending browser sign-in for this issuer and profile directory.
func (s ProfileStore) browserLoginRef(normalizedIssuer string) string {
	return "browser-login-v1-" + profileKey(normalizedIssuer+"\x00"+filepath.Clean(s.Path))
}

// AbandonLocalSignIn forgets this issuer's local sign-in, pending approval and staged changes without
// reading any secret (Tailscale model, user decision 12-07): `pb login` and `pb pair` then start from a
// clean state whatever was left (revoked or expired session, half reset, unreadable or locked store).
// Secrets in a store that cannot be reached right now are abandoned, not a precondition.
func (s ProfileStore) AbandonLocalSignIn(issuer string) error {
	normalized, err := NormalizeIssuer(issuer)
	if err != nil {
		return err
	}
	var errs []error
	errs = append(errs, repairOwnDirectory(s.Path))
	if files, ok := s.Secrets.(FileSecretStore); ok {
		errs = append(errs, repairOwnDirectory(files.Dir))
		// Removed directly: Delete validates the file first, and a damaged file is what is being replaced.
		if err := os.Remove(files.path(s.browserLoginRef(normalized))); err != nil && !credentialAbsenceOnly(err) {
			errs = append(errs, err)
		}
	} else if s.Secrets != nil {
		_ = s.Secrets.Delete(s.browserLoginRef(normalized)) // a locked keyring keeps it; it is never read again
	}
	for _, path := range []string{s.profilePath(normalized), s.authTransactionPath(normalized), s.refreshAttemptPath(normalized)} {
		if err := os.Remove(path); err != nil && !credentialAbsenceOnly(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// PrepareSignIn makes this issuer's local state ready for a new sign-in: staged changes recover and a saved
// sign-in, if any, has its secrets. Otherwise that state is abandoned (AbandonLocalSignIn), never refused.
func (s ProfileStore) PrepareSignIn(issuer string) error {
	if s.signInStateUsable(issuer) {
		return nil
	}
	if err := s.AbandonLocalSignIn(issuer); err != nil {
		return err
	}
	return s.Recover(issuer)
}

func (s ProfileStore) signInStateUsable(issuer string) bool {
	if s.Recover(issuer) != nil {
		return false
	}
	if _, err := s.Load(issuer); errors.Is(err, ErrNoCredentials) {
		return true
	} else if err != nil {
		return false
	}
	_, err := s.CredentialFor(issuer)
	return err == nil
}
