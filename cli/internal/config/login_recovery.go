package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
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
	if err := ensureProfileDirectory(filepath.Dir(s.profilePath(normalized))); err != nil {
		errs = append(errs, err)
	}
	// The same lock as every profile writer: a daemon refresh never resurrects what is removed here.
	lock := newSharedLock(s.profilePath(normalized) + ".lock")
	if err := lock.Lock(); err != nil {
		return errors.Join(append(errs, err)...)
	}
	defer func() { _ = lock.Unlock() }()
	for _, path := range []string{s.profilePath(normalized), s.authTransactionPath(normalized), s.refreshAttemptPath(normalized)} {
		errs = append(errs, removeOrMoveAside(path))
	}
	return errors.Join(errs...)
}

// removeOrMoveAside removes a file of Paperboat's own state; what cannot be removed (a directory in its
// place, an entry left by another owner) is moved aside so a new one can be written.
func removeOrMoveAside(path string) error {
	err := os.Remove(path)
	if err == nil || credentialAbsenceOnly(err) {
		return nil
	}
	//paperboat:allow-source-policy atomic-replacement owner=config reason=move-aside-unusable-own-credential-state
	if renameErr := os.Rename(path, fmt.Sprintf("%s.replaced-%d", path, time.Now().UnixNano())); renameErr != nil {
		return errors.Join(err, renameErr)
	}
	return nil
}

// PrepareSignIn makes this issuer's local state ready for a new sign-in: staged changes recover and a saved
// sign-in, if any, has its secrets. Otherwise that state is abandoned (AbandonLocalSignIn), never refused.
func (s ProfileStore) PrepareSignIn(issuer string) error {
	usable, err := s.signInStateUsable(issuer)
	if err != nil || usable {
		return err
	}
	if err := s.AbandonLocalSignIn(issuer); err != nil {
		return err
	}
	return s.Recover(issuer)
}

// signInStateUsable reports whether the local state can be used as it is. Another sign-in or refresh holding
// the profile lock is an error, never a reason to drop a sign-in that may be valid.
func (s ProfileStore) signInStateUsable(issuer string) (bool, error) {
	if err := s.Recover(issuer); errors.Is(err, errSharedLockTimeout) {
		return false, errors.Join(ErrLoginInProgress, err)
	} else if err != nil {
		return false, nil
	}
	if _, err := s.Load(issuer); errors.Is(err, ErrNoCredentials) {
		return true, nil
	} else if err != nil {
		return false, nil
	}
	_, err := s.CredentialFor(issuer)
	if errors.Is(err, errSharedLockTimeout) {
		return false, errors.Join(ErrLoginInProgress, err)
	}
	return err == nil, nil
}
