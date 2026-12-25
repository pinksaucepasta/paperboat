//go:build linux

package mobile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// Saved accounts (CONTRACT.md accounts.list, account.switch). Every account signed in on this device has its own slot,
// dataDir/accounts/<id>/: its profile and peer keys (profiles/), its server, workspace choice and pinned local domain.
// Its received files are in Inbox/<id>/, and its secrets are the Keystore store's "<id>/" refs, listed in the slot's
// secret-refs file so that removing the slot removes exactly those and nothing of another account. One slot is current
// (accounts/current); the core works only in it, and a switch chooses another one and reopens the core. As Tailscale's
// profiles (ipn/ipnlocal/profiles.go: one current profile, the others stay signed in; UserSwitcherView.kt switches
// without signing in again).
const (
	accountsDir    = "accounts"
	currentFile    = "current"
	slotServer     = "server"
	secretRefsFile = "secret-refs"
)

func validSlot(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

func slotDir(dataDir, id string) string { return filepath.Join(dataDir, accountsDir, id) }

func newSlot(dataDir string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	return id, os.MkdirAll(filepath.Join(slotDir(dataDir, id), "profiles"), 0o700)
}

// currentSlot is the slot the core opens: the one chosen last, else a new empty one (a device never signed in).
func currentSlot(dataDir string) (string, error) {
	raw, _ := os.ReadFile(filepath.Join(dataDir, accountsDir, currentFile))
	if id := strings.TrimSpace(string(raw)); validSlot(id) {
		if info, err := os.Stat(slotDir(dataDir, id)); err == nil && info.IsDir() {
			return id, nil
		}
	}
	id, err := newSlot(dataDir)
	if err != nil {
		return "", err
	}
	return id, chooseSlot(dataDir, id)
}

func chooseSlot(dataDir, id string) error {
	if err := os.MkdirAll(filepath.Join(dataDir, accountsDir), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dataDir, accountsDir, currentFile), []byte(id+"\n"), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

// savedAccount is a slot with a signed-in account.
type savedAccount struct {
	slot    string
	issuer  string
	profile config.Profile
	used    time.Time
}

// loadSlot reads the slot's signed-in account; false for an empty slot (never signed in, signed out, or revoked).
func loadSlot(dataDir string, platform Platform, id string) (savedAccount, bool) {
	dir := slotDir(dataDir, id)
	raw, err := os.ReadFile(filepath.Join(dir, slotServer))
	if err != nil {
		return savedAccount{}, false
	}
	issuer, err := serverAddress(string(raw))
	if err != nil {
		return savedAccount{}, false
	}
	profile, err := slotStore(dataDir, platform, id).Load(issuer)
	if err != nil || profile.CLIClientSessionID == "" {
		return savedAccount{}, false
	}
	info, err := os.Stat(dir)
	if err != nil {
		return savedAccount{}, false
	}
	return savedAccount{slot: id, issuer: issuer, profile: profile, used: info.ModTime()}, true
}

// savedAccounts is every slot with a signed-in account, most recently used first.
func savedAccounts(dataDir string, platform Platform) []savedAccount {
	entries, _ := os.ReadDir(filepath.Join(dataDir, accountsDir))
	var out []savedAccount
	for _, entry := range entries {
		if !entry.IsDir() || !validSlot(entry.Name()) {
			continue
		}
		if account, ok := loadSlot(dataDir, platform, entry.Name()); ok {
			out = append(out, account)
		}
	}
	slices.SortFunc(out, func(a, b savedAccount) int { return b.used.Compare(a.used) })
	return out
}

// onlyOwnServer: an account is signed in on this device, and every one is on own. A slot that cannot be read is not.
func onlyOwnServer(dataDir string, platform Platform, own string) bool {
	entries, err := os.ReadDir(filepath.Join(dataDir, accountsDir))
	if err != nil {
		return false
	}
	signedIn := false
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !validSlot(id) || slotEmpty(dataDir, platform, id) {
			continue
		}
		if account, ok := loadSlot(dataDir, platform, id); !ok || account.issuer != own {
			return false
		}
		signedIn = true
	}
	return signedIn
}

func slotStore(dataDir string, platform Platform, id string) config.ProfileStore {
	return config.ProfileStore{Path: slotDir(dataDir, id), Secrets: newSlotSecrets(dataDir, platform, id)}
}

// removeSlot deletes the slot's secrets, then its files and received files. A secret that could not be deleted keeps
// the slot (and its list of refs), so the next start removes the rest instead of leaving it sealed forever.
func removeSlot(dataDir string, platform Platform, id string) error {
	secrets := newSlotSecrets(dataDir, platform, id)
	if err := secrets.deleteAll(); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(dataDir, "Inbox", id))
	return os.RemoveAll(slotDir(dataDir, id))
}

// removeEmptySlots removes every slot but keep that surely holds no signed-in account: an "Add account" left
// unfinished, or a sign-out the app was killed in the middle of. A slot that only could not be read now is kept: its
// account must not be signed out by one failed read.
func removeEmptySlots(dataDir string, platform Platform, keep string) {
	entries, _ := os.ReadDir(filepath.Join(dataDir, accountsDir))
	for _, entry := range entries {
		if id := entry.Name(); entry.IsDir() && validSlot(id) && id != keep && slotEmpty(dataDir, platform, id) {
			_ = removeSlot(dataDir, platform, id)
		}
	}
}

// slotEmpty: the slot has no server (never finished a sign-in) or its server has no saved sign-in.
func slotEmpty(dataDir string, platform Platform, id string) bool {
	raw, err := os.ReadFile(filepath.Join(slotDir(dataDir, id), slotServer))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	issuer, parseErr := serverAddress(string(raw))
	if err != nil || parseErr != nil {
		return false
	}
	profile, err := slotStore(dataDir, platform, id).Load(issuer)
	return errors.Is(err, config.ErrNoCredentials) || err == nil && profile.CLIClientSessionID == ""
}

// slotSecrets is the config.SecretStore of one slot over the Kotlin Keystore-backed store: every ref is prefixed with
// the slot, and listed in the slot's secret-refs file before it is written.
type slotSecrets struct {
	platform Platform
	prefix   string
	index    string
	mu       *sync.Mutex
}

// slotLocks serializes each slot's secret-refs file across the stores that open it (the core's, removeSlot's).
var slotLocks sync.Map

func newSlotSecrets(dataDir string, platform Platform, id string) slotSecrets {
	mu, _ := slotLocks.LoadOrStore(id, &sync.Mutex{})
	return slotSecrets{platform: platform, prefix: id + "/", index: filepath.Join(slotDir(dataDir, id), secretRefsFile), mu: mu.(*sync.Mutex)}
}

// errSecretUnreadable: Android's Keystore could not be used right now (busy, or not unlocked yet after a reboot). A
// key that is gone for good is not this: Kotlin forgets that secret and answers "not found" (signed out).
var errSecretUnreadable = errors.New("the phone's secure storage could not be read")

func (s slotSecrets) Get(ref string) (string, error) {
	value, err := s.platform.SecretGet(s.prefix + ref)
	if err != nil {
		return "", errors.Join(errSecretUnreadable, err)
	}
	if value == "" {
		return "", config.ErrSecretNotFound
	}
	return value, nil
}

func (s slotSecrets) Set(ref, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	refs := s.refs()
	if !slices.Contains(refs, ref) {
		if err := s.write(append(refs, ref)); err != nil {
			return err
		}
	}
	return s.platform.SecretSet(s.prefix+ref, value)
}

func (s slotSecrets) Delete(ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.platform.SecretDelete(s.prefix + ref); err != nil {
		return err
	}
	refs := s.refs()
	if i := slices.Index(refs, ref); i >= 0 {
		return s.write(slices.Delete(refs, i, i+1))
	}
	return nil
}

// deleteAll deletes every secret of the slot; the refs that could not be deleted stay listed.
func (s slotSecrets) deleteAll() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []string
	var errs []error
	for _, ref := range s.refs() {
		if err := s.platform.SecretDelete(s.prefix + ref); err != nil {
			kept, errs = append(kept, ref), append(errs, err)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.Join(append(errs, s.write(kept))...)
}

func (s slotSecrets) refs() []string {
	raw, _ := os.ReadFile(s.index)
	return strings.Fields(string(raw))
}

func (s slotSecrets) write(refs []string) error {
	if err := os.MkdirAll(filepath.Dir(s.index), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(s.index, []byte(strings.Join(refs, "\n")+"\n"), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

// accountsList is every account signed in on this device, the current one marked.
func (c *Core) accountsList(arguments) (any, error) {
	items := []map[string]any{}
	for _, a := range savedAccounts(c.dataDir, c.platform) {
		items = append(items, map[string]any{
			"id": a.slot, "email": a.profile.Account.Email, "displayName": a.profile.Account.DisplayName,
			"serverUrl": a.issuer, "customServer": a.issuer != c.buildIssuer, "current": a.slot == c.slot,
		})
	}
	return map[string]any{"items": items}, nil
}

// accountSwitch makes another saved account current ({id: ""} starts an empty slot for signing in one more). The
// accounts stay signed in; Kotlin reopens the core in the chosen slot, which stops everything of this one.
func (c *Core) accountSwitch(a arguments) (any, error) {
	id := a.str("id")
	if id != "" && !validSlot(id) {
		return nil, failure("invalid_request", "Choose an account from the list.", nil)
	}
	if id != "" {
		if _, ok := loadSlot(c.dataDir, c.platform, id); !ok {
			return nil, failure("not_found", "This account is no longer signed in on this phone. Sign in to it again.", nil)
		}
	}
	c.mu.Lock()
	if c.signingOut {
		c.mu.Unlock()
		return nil, failure("busy", "Paperboat is signing out. Try again in a moment.", nil)
	}
	c.mu.Unlock()
	_, _ = c.signInCancel(nil) // a sign-in in progress belongs to this slot; the server forgets its code too
	if id == c.slot {
		return nil, nil
	}
	if id == "" {
		if _, ok := loadSlot(c.dataDir, c.platform, c.slot); !ok {
			return nil, nil // already in an empty slot: that is where the next account signs in
		}
		var err error
		if id, err = newSlot(c.dataDir); err != nil {
			return nil, failure("internal", "Paperboat could not prepare another account. Restart the app.", err)
		}
	}
	now := time.Now()
	_ = os.Chtimes(slotDir(c.dataDir, c.slot), now, now) // most recently used: the account to return to after a sign-out
	if err := chooseSlot(c.dataDir, id); err != nil {
		return nil, failure("internal", "Paperboat could not switch accounts. Restart the app.", err)
	}
	return nil, nil
}
