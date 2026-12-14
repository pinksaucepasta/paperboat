package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// `pb update check` reads the signed release itself: it needs no service, updater or sign-in, and a failed read is
// an error, never "up to date".
func TestUpdateCheckReadsTheSignedReleaseWithoutAService(t *testing.T) {
	shorttemp.LocalRoot(t)
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	latest, readErr := "2026.09.30.9", error(nil)
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.releaseVersion = func(context.Context) (string, error) { return latest, readErr }
	})
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"update", "check", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("check failed: %d %q %q", code, stdout.String(), stderr.String())
	}
	var envelope struct {
		Data updateCheckResult `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil || envelope.Data.LatestVersion != latest || !envelope.Data.UpdateAvailable || !envelope.Data.Verified {
		t.Fatalf("check result %+v (%v)", envelope, err)
	}
	readErr = errors.New("signature verification failed")
	stdout.Reset()
	if code := run(ctx, []string{"update", "check", "--json"}, &stdout, &stderr); code == 0 {
		t.Fatalf("a failed signed read reported %q", stdout.String())
	}
}

// A custom build has no official release source: the check says so and names --from instead of failing generically.
func TestUpdateCheckOnACustomBuildSaysSoAndNamesFrom(t *testing.T) {
	previous := buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultReleaseURL = previous })
	buildinfo.DefaultReleaseURL = ""
	_, err := fetchSignedReleaseVersion(t.Context())
	if message := userFacingError(err); !strings.Contains(message, "custom build") || !strings.Contains(message, "pb update --from") {
		t.Fatalf("a custom build's check says %q (%v)", message, err)
	}
}

// pb update's help says how each --from file is trusted: a bundle by its signed release metadata, a plain build by
// root ownership (and its signature on Windows), not root ownership alone for every file.
func TestUpdateHelpSaysABundleIsVerifiedByItsSignedMetadata(t *testing.T) {
	help := commandHelpDetails["pb update"]
	for _, want := range []string{".pb-update bundle", "verified by its signed release metadata", "A plain pb build has no such proof"} {
		if !strings.Contains(help, want) {
			t.Errorf("pb update help lacks %q: %s", want, help)
		}
	}
}
