package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// A release is signed into next first and into stable after the rollout: next adds next/… targets beside an
// unchanged stable set, stable then drops the next targets it caught up with, next must stay ahead of stable, and
// a release that never went green (next only) is replaced in next by the following one without reaching stable.
// The self-host bundle follows the same lifecycle.
func TestNextChannelLifecycle(t *testing.T) {
	t.Setenv("PAPERBOAT_TUF_CI", "1")
	repository := filepath.Join(t.TempDir(), "repository")
	if err := initializeTestRepository(t, repository); err != nil {
		t.Fatal(err)
	}
	signed := func() map[string]string { // target name -> version
		t.Helper()
		targets, err := metadata.Targets().FromFile(filepath.Join(repository, "metadata", "targets.json"))
		if err != nil {
			t.Fatal(err)
		}
		versions := map[string]string{}
		for name, info := range targets.Signed.Targets {
			if isVersionTarget(name) {
				continue
			}
			if isSelfhostTarget(name) {
				versions[name] = selfhostTargetPattern.FindStringSubmatch(name)[1]
				continue
			}
			custom, err := decodeAndValidateAssetTargetCustom(*info.Custom, time.Now().UTC())
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if custom.ReleaseIndex.Targets[0].TargetPath != name || custom.ReleaseIndex.Channel != map[bool]string{true: "next", false: "stable"}[name[:5] == "next/"] {
				t.Fatalf("%s carries target path %q in channel %q", name, custom.ReleaseIndex.Targets[0].TargetPath, custom.ReleaseIndex.Channel)
			}
			versions[name] = custom.Version
		}
		return versions
	}
	expect := func(step string, want map[string]string) {
		t.Helper()
		if err := verifyPublished(repository); err != nil {
			t.Fatalf("%s: verify-published: %v", step, err)
		}
		got := signed()
		for _, target := range supportedReleaseTargets() {
			for _, channel := range []string{releaseindex.ChannelStable, releaseindex.ChannelNext} {
				name := releaseindex.TargetPath(channel, target.platform, target.architecture)
				if got[name] != want[channel] {
					t.Fatalf("%s: %s = %q, want %q (all: %v)", step, name, got[name], want[channel], got)
				}
			}
		}
		for _, arch := range []string{"amd64", "arm64"} {
			for channel, prefix := range map[string]string{"selfhost-stable": "", "selfhost-next": "next/"} {
				found := ""
				for name, version := range got {
					if name == prefix+"selfhost/"+version+"/paperboat-selfhost-linux-"+arch+".tar.gz" {
						found = version
					}
				}
				if found != want[channel] {
					t.Fatalf("%s: %s %s = %q, want %q (all: %v)", step, channel, arch, found, want[channel], got)
				}
			}
		}
	}
	bundles := t.TempDir()
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.WriteFile(filepath.Join(bundles, "paperboat-selfhost-linux-"+arch+".tar.gz"), []byte("bundle "+arch), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	release := func(version, channel string) error {
		if err := publishTestChannel(t, repository, version, channel); err != nil {
			return err
		}
		return addTestSelfhost(t, repository, version, bundles, channel)
	}

	if err := release("2026.12.01.1", "stable"); err != nil {
		t.Fatal(err)
	}
	expect("first stable release", map[string]string{"stable": "2026.12.01.1", "selfhost-stable": "2026.12.01.1"})
	if err := release("2026.12.02.1", "next"); err != nil {
		t.Fatal(err)
	}
	expect("released into next", map[string]string{"stable": "2026.12.01.1", "next": "2026.12.02.1", "selfhost-stable": "2026.12.01.1", "selfhost-next": "2026.12.02.1"})
	if err := publishTestChannel(t, repository, "2026.12.02.1", "next"); err == nil {
		t.Fatal("the same version was signed into next twice")
	}
	if err := release("2026.12.02.1", "stable"); err != nil {
		t.Fatal(err)
	}
	expect("rollout green, moved to stable", map[string]string{"stable": "2026.12.02.1", "selfhost-stable": "2026.12.02.1"})
	if err := publishTestChannel(t, repository, "2026.12.02.1", "next"); err == nil {
		t.Fatal("a stable version was signed into next")
	}
	if err := release("2026.12.03.1", "next"); err != nil {
		t.Fatal(err)
	}
	if err := release("2026.12.04.1", "next"); err != nil { // the earlier release never went to stable
		t.Fatal(err)
	}
	expect("a red release is replaced in next", map[string]string{"stable": "2026.12.02.1", "next": "2026.12.04.1", "selfhost-stable": "2026.12.02.1", "selfhost-next": "2026.12.04.1"})
	if err := rollout(repository); err != nil {
		t.Fatalf("rollout policy change with both channels signed: %v", err)
	}
	if err := release("2026.12.04.1", "stable"); err != nil {
		t.Fatal(err)
	}
	expect("next caught up again", map[string]string{"stable": "2026.12.04.1", "selfhost-stable": "2026.12.04.1"})

	// A quarantined release is withdrawn for good: every later index names it.
	if err := mutateRollout(repository, "quarantine", 1<<41, 0); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"2026.12.05.1", "2026.12.06.1"} {
		if err := release(version, "stable"); err != nil {
			t.Fatal(err)
		}
		targets, err := metadata.Targets().FromFile(filepath.Join(repository, "metadata", "targets.json"))
		if err != nil {
			t.Fatal(err)
		}
		custom, err := decodeAndValidateAssetTargetCustom(*targets.Signed.Targets["pb-linux-amd64"].Custom, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if index := custom.ReleaseIndex; index.Permits("2026.12.04.1") || !index.Permits("2026.12.02.1") || !index.Permits(version) || len(index.RevokedVersions) != 1 {
			t.Fatalf("release %s withdraws %v", version, index.RevokedVersions)
		}
	}
}

// rollout re-signs the deployment policy of every pb target, of both channels.
func rollout(repository string) error {
	return mutateRollout(repository, "pause", 1<<40, 0)
}

// A signed set where next is not ahead of stable never passes the publication check.
func TestNextMustBeAheadOfStable(t *testing.T) {
	for name, published := range map[string]map[string]string{
		"pb next equal":        {"pb-linux-amd64": "2026.12.02.1", "next/pb-linux-amd64": "2026.12.02.1"},
		"pb next older":        {"pb-linux-amd64": "2026.12.02.1", "next/pb-linux-amd64": "2026.12.01.9"},
		"self-host next older": {"selfhost/2026.12.02.1/paperboat-selfhost-linux-amd64.tar.gz": "2026.12.02.1", "next/selfhost/2026.12.01.1/paperboat-selfhost-linux-arm64.tar.gz": "2026.12.01.1"},
	} {
		if verifyNextIsAhead(published) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := verifyNextIsAhead(map[string]string{"pb-linux-amd64": "2026.12.02.1", "next/pb-linux-amd64": "2026.12.02.2", "next/pb-darwin-arm64": "2026.12.02.2", "selfhost/2026.12.02.1/paperboat-selfhost-linux-amd64.tar.gz": "2026.12.02.1", "next/selfhost/2026.12.02.2/paperboat-selfhost-linux-amd64.tar.gz": "2026.12.02.2"}); err != nil {
		t.Fatalf("next ahead of stable: %v", err)
	}
}
