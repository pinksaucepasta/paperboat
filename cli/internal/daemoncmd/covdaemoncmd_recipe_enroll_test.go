package daemoncmd

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/zalando/go-keyring"
)

// The production loadConfig keeps the loaded config's server URL unless PAPERBOAT_CONTROL_URL overrides it: a valid
// override is trimmed and normalised, an invalid one is refused (nothing is signed in against a guess), and a loader
// failure is reported as it is.
func TestCovDaemonCmdProductionRecipeEnrollStepsLoadConfigOverridesServerURL(t *testing.T) {
	loaderErr := errors.New("the stored configuration is unreadable")
	for _, test := range []struct {
		name      string
		env       string
		loaderErr error
		wantURL   string
		wantErr   bool
	}{
		{"no override keeps the loaded URL", "", nil, "https://api.example.test", false},
		{"override is trimmed and normalised", "  https://control.example.test/  ", nil, "https://control.example.test", false},
		{"a non-loopback http override is refused", "http://control.example.test", nil, "", true},
		{"a loader failure wins over the override", "https://control.example.test", loaderErr, "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := recipeEnrollConfig(t)
			steps := productionRecipeEnrollSteps(func() (*config.Config, error) {
				if test.loaderErr != nil {
					return nil, test.loaderErr
				}
				return cfg, nil
			}, "unused", t.TempDir(), io.Discard)
			t.Setenv("PAPERBOAT_CONTROL_URL", test.env)
			got, err := steps.loadConfig()
			switch {
			case test.loaderErr != nil:
				if !errors.Is(err, test.loaderErr) || got != nil {
					t.Fatalf("cfg=%v err=%v, want the loader failure verbatim", got, err)
				}
			case test.wantErr:
				if err == nil || got != nil {
					t.Fatalf("cfg=%v err=%v, want the invalid override refused", got, err)
				}
			default:
				if err != nil || got != cfg || got.ServerURL != test.wantURL {
					t.Fatalf("cfg=%+v err=%v, want the loaded config at %s", got, err, test.wantURL)
				}
			}
		})
	}
}

// The production saveKey is recipeenroll.SaveKey: root's key lands next to the config as is, the answer is the machine
// key's public half, and a key whose machine half is unreadable writes nothing.
func TestCovDaemonCmdProductionRecipeEnrollStepsSaveKeyWritesRootKeyAsIs(t *testing.T) {
	unusedLoader := func() (*config.Config, error) { return nil, errors.New("loadConfig is not used here") }
	steps := productionRecipeEnrollSteps(unusedLoader, "unused", t.TempDir(), io.Discard)
	key := recipekey.File{TokenID: "tokencovab", PrivateKey: bytes.Repeat([]byte{5}, 32), Machine: bytes.Repeat([]byte{9}, 32)}

	cfg := recipeEnrollConfig(t)
	public, err := steps.saveKey(cfg, key)
	if err != nil {
		t.Fatalf("saveKey: %v", err)
	}
	wantPublic, err := key.MachinePublic()
	if err != nil {
		t.Fatal(err)
	}
	if len(public) != hybridkem.PublicKeySize || !bytes.Equal(public, wantPublic) {
		t.Fatalf("public half = %x, want the machine key's %x", public, wantPublic)
	}
	saved, ok, err := recipekey.Load(cfg.Path())
	if err != nil || !ok {
		t.Fatalf("the saved recipe key: ok=%v err=%v", ok, err)
	}
	if saved.TokenID != key.TokenID || !bytes.Equal(saved.PrivateKey, key.PrivateKey) || !bytes.Equal(saved.Machine, key.Machine) {
		t.Fatalf("the saved recipe key is not root's key as sent: %+v", saved)
	}

	badCfg := recipeEnrollConfig(t)
	badKey := key
	badKey.Machine = []byte{1, 2, 3}
	if _, err := steps.saveKey(badCfg, badKey); err == nil || !strings.Contains(err.Error(), "read the recipe machine key") {
		t.Fatalf("an unreadable machine key: err=%v", err)
	}
	if _, err := os.Stat(recipekey.Path(badCfg.Path())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unreadable key was written: %v", err)
	}
}

// The production identity reads this machine's registration from the runtime state root: none yet is os.ErrNotExist
// (the enrolment then runs setup), and a saved registration answers its machine id and public identity key.
func TestCovDaemonCmdProductionRecipeEnrollStepsIdentityReadsTheRegistration(t *testing.T) {
	unusedLoader := func() (*config.Config, error) { return nil, errors.New("loadConfig is not used here") }
	root := t.TempDir()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
	steps := productionRecipeEnrollSteps(unusedLoader, "unused", root, io.Discard)

	if machineID, publicKey, err := steps.identity(); !errors.Is(err, os.ErrNotExist) || machineID != "" || publicKey != "" {
		t.Fatalf("identity before enrollment = %q, %q, %v; want empty and os.ErrNotExist", machineID, publicKey, err)
	}

	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	publicKey := base64.RawURLEncoding.EncodeToString(key.Public())
	if err := store.SaveRegistration(identity.Registration{ServerURL: "https://api.example.test", MachineID: "mach_cov", EnvironmentID: "env_cov", PublicKeyID: key.ID, PublicIdentityKey: publicKey, InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enrollment.RuntimeIdentityFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if machineID, gotPublicKey, err := steps.identity(); err != nil || machineID != "mach_cov" || gotPublicKey != publicKey {
		t.Fatalf("identity = %q, %q, %v; want mach_cov and the registration's public key", machineID, gotPublicKey, err)
	}
}

// noCredentialStore gives the test the session of a service, without a key store: never the keychain of whoever runs it.
func noCredentialStore(t *testing.T) {
	t.Helper()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	keyring.MockInitWithError(errors.New("no key store in this test"))
	t.Cleanup(keyring.MockInit)
}

// The production sign-in refuses a config whose credential profile directory is not absolute, before it touches any
// store or the server, and returns no undo for a sign-in that never happened.
func TestCovDaemonCmdProductionRecipeEnrollStepsSignInRefusesAnUnusableStoreConfig(t *testing.T) {
	noCredentialStore(t)
	unusedLoader := func() (*config.Config, error) { return nil, errors.New("loadConfig is not used here") }
	steps := productionRecipeEnrollSteps(unusedLoader, "unused", t.TempDir(), io.Discard)
	cfg := recipeEnrollConfig(t)
	cfg.Auth.ProfileDir = "relative-profiles"
	session := clientapi.TokenSet{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 3600, CLIClientSessionID: "cls_cov"}
	undo, err := steps.signIn(t.Context(), cfg, session)
	if undo != nil || err == nil || !strings.Contains(err.Error(), "auth.profile_dir must be an absolute path") {
		t.Fatalf("signIn = undo %v, err %v; want no undo and the profile dir refusal", undo != nil, err)
	}
}
