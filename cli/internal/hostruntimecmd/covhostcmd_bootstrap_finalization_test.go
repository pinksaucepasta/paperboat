//go:build !windows

package hostruntimecmd

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// TestCovHostCmdValidateBootstrapFinalizationRequiresExactCurrentEnrollment drives the real
// validateBootstrapFinalization wrapper (store read + profile load + binding), not just the pure
// binding helper: an expired-but-ready enrollment matching the stored registration and the current
// profile passes, while a foreign profile account, a not-ready checkpoint, a missing profile and a
// missing registration are each refused with their distinct wrapped error.
func TestCovHostCmdValidateBootstrapFinalizationRequiresExactCurrentEnrollment(t *testing.T) {
	for _, scenario := range []string{"matching", "foreign-profile", "not-ready", "missing-profile", "missing-registration"} {
		t.Run(scenario, func(t *testing.T) {
			store, record := covHostCmdFinalizationFixture(t, scenario)
			err := validateBootstrapFinalization(store, record)
			switch scenario {
			case "matching":
				if err != nil {
					t.Fatalf("matching enrollment refused: %v", err)
				}
			case "foreign-profile":
				if !errors.Is(err, bootstrap.ErrResumeBinding) || !strings.Contains(err.Error(), "existing enrollment profile") {
					t.Fatalf("foreign profile account accepted or wrong error: %v", err)
				}
			case "not-ready":
				if !errors.Is(err, bootstrap.ErrResumeBinding) || !strings.Contains(err.Error(), "existing enrollment finalization") {
					t.Fatalf("not-ready enrollment accepted or wrong error: %v", err)
				}
			case "missing-profile":
				if !errors.Is(err, config.ErrNoCredentials) || !strings.Contains(err.Error(), "load enrolled account for finalization") {
					t.Fatalf("missing profile accepted or wrong error: %v", err)
				}
			case "missing-registration":
				if err == nil || !strings.Contains(err.Error(), "read existing enrollment for finalization") {
					t.Fatalf("missing registration accepted or wrong error: %v", err)
				}
			}
		})
	}
}

// covHostCmdFinalizationFixture mirrors bootstrapRecoveryProfileFixture: the config and profile live
// under a test statedir base (root ignores PAPERBOAT_CONFIG), and the identity store holds the
// registration the resume record must bind to. The material is expired on purpose: finalization of a
// ready enrollment must not renew or re-check pairing authority.
func covHostCmdFinalizationFixture(t *testing.T, scenario string) (*identity.Store, bootstrap.ResumeRecord) {
	t.Helper()
	const serverURL = "https://control.example.test"
	t.Setenv("HOME", t.TempDir())
	t.Setenv(config.EnvConfigPath, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = serverURL
	cfg.Auth.AllowFileFallback = true
	cfg.Auth.ProfileDir = filepath.Join(t.TempDir(), "profiles")
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	profiles, err := config.ProfileStoreFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	profileAccount := "account_1"
	if scenario == "foreign-profile" {
		profileAccount = "account_other"
	}
	if scenario != "missing-profile" {
		credential := config.Credential{AccessToken: "access-current", RefreshToken: "refresh-current", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}
		if err := profiles.Save(config.Profile{Issuer: serverURL, Account: config.Account{ID: profileAccount}, CLIClientSessionID: "cli-current", AccessExpiresAt: credential.ExpiresAt}, credential); err != nil {
			t.Fatal(err)
		}
	}
	store, err := identity.Open(identity.Config{StateRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	material := testClientBootstrapMaterial(serverURL, time.Now().Add(-time.Minute))
	public := base64.RawURLEncoding.EncodeToString(store.Current().Public())
	if scenario != "missing-registration" {
		registration := identity.Registration{ServerURL: serverURL, AccountID: "account_1", MachineID: material.UserMachineID, EnvironmentID: material.EnvironmentID, PublicKeyID: store.Current().ID, PublicIdentityKey: public, InboxPath: filepath.Join(t.TempDir(), "inbox"), InstallationGeneration: material.InstallationGeneration, UpdatedAt: time.Now()}
		if err := store.SaveRegistration(registration); err != nil {
			t.Fatal(err)
		}
	}
	record := bootstrap.ResumeRecord{ServerURL: serverURL, PublicIdentityKey: public, Material: &material, RuntimeReady: true, RuntimeEnrolled: true, ClientInstalled: true}
	if scenario == "not-ready" {
		record.RuntimeReady = false
	}
	return store, record
}
