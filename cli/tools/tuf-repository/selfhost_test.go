package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

func publishTestRelease(t *testing.T, repository, version string) {
	t.Helper()
	if err := publishTestChannel(t, repository, version, "stable"); err != nil {
		t.Fatal(err)
	}
}

func publishTestChannel(t *testing.T, repository, version, channel string) error {
	t.Helper()
	artifacts := t.TempDir()
	for _, target := range supportedReleaseTargets() {
		name := releaseAssetName(target.platform, target.architecture)
		if err := os.WriteFile(filepath.Join(artifacts, name), []byte("asset "+version+" "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	evidence := map[string]string{}
	for _, architecture := range []string{"amd64", "arm64"} {
		body, _ := json.Marshal(windowsNativeQualification{Schema: windowsNativeQualificationSchema, ReleaseVersion: version, Platform: "windows", Architecture: architecture, Status: "passed", NativeTested: true, WindowsBuild: "26100", Runner: "windows-" + architecture + "-test"})
		path := filepath.Join(artifacts, windowsNativeQualificationTarget(architecture))
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		evidence[architecture] = path
	}
	return publishWithPolicy(repository, version, artifacts, evidence, 1, "routine", false, false, "", "", channel)
}

// addTestSelfhost adds the bundles as the release job does: the version file is written from what is already signed.
func addTestSelfhost(t *testing.T, repository, version, bundles, channel string) error {
	t.Helper()
	app := filepath.Join(t.TempDir(), releaseindex.AndroidAsset)
	if err := os.WriteFile(app, []byte("app "+version), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeVersionFile(repository, version, bundles, app); err != nil {
		return err
	}
	return addSelfhost(repository, version, bundles, channel)
}

// The self-host bundle becomes two signed targets next to pb's: verify-published accepts them, a later pb release
// keeps them, and the next bundle replaces them.
func TestSelfhostBundleTargetsAreSignedAndKept(t *testing.T) {
	t.Setenv("PAPERBOAT_TUF_CI", "1")
	repository := filepath.Join(t.TempDir(), "repository")
	if err := initializeTestRepository(t, repository); err != nil {
		t.Fatal(err)
	}
	publishTestRelease(t, repository, "2026.11.19.1")
	bundles := t.TempDir()
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.WriteFile(filepath.Join(bundles, "paperboat-selfhost-linux-"+arch+".tar.gz"), []byte("bundle "+arch), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := addTestSelfhost(t, repository, "2026.11.19.1", bundles, "stable"); err != nil {
		t.Fatal(err)
	}
	if err := verifyPublished(repository); err != nil {
		t.Fatalf("published set with the self-host bundle: %v", err)
	}
	signed := func() map[string]*metadata.TargetFiles {
		targets, err := metadata.Targets().FromFile(filepath.Join(repository, "metadata", "targets.json"))
		if err != nil {
			t.Fatal(err)
		}
		return targets.Signed.Targets
	}
	target := signed()["selfhost/2026.11.19.1/paperboat-selfhost-linux-arm64.tar.gz"]
	if target == nil || target.Custom == nil {
		t.Fatal("self-host bundle target missing")
	}
	var custom selfhostTargetCustom
	if err := json.Unmarshal(*target.Custom, &custom); err != nil || custom.URL != "https://github.com/"+releaseRepository()+"/releases/download/selfhost-2026.11.19.1/paperboat-selfhost-linux-arm64.tar.gz" {
		t.Fatalf("self-host target download URL = %+v, %v", custom, err)
	}
	unsigned := *target
	unsigned.Custom = nil
	if validateSelfhostTarget("selfhost/2026.11.19.1/paperboat-selfhost-linux-arm64.tar.gz", &unsigned) == nil {
		t.Fatal("a self-host target without its download URL was accepted")
	}
	publishTestRelease(t, repository, "2026.11.19.2")
	if signed()["selfhost/2026.11.19.1/paperboat-selfhost-linux-amd64.tar.gz"] == nil {
		t.Fatal("a pb release dropped the self-host bundle target")
	}
	if err := addTestSelfhost(t, repository, "2026.11.19.2", bundles, "stable"); err != nil {
		t.Fatal(err)
	}
	if targets := signed(); targets["selfhost/2026.11.19.1/paperboat-selfhost-linux-amd64.tar.gz"] != nil || targets["selfhost/2026.11.19.2/paperboat-selfhost-linux-amd64.tar.gz"] == nil {
		t.Fatal("the next bundle did not replace the previous one")
	}
}

// Every stable version stays signed: later releases, pb's own publications and rollout changes leave its entry as it was.
func TestEveryStableVersionStaysSigned(t *testing.T) {
	t.Setenv("PAPERBOAT_TUF_CI", "1")
	repository, bundles := filepath.Join(t.TempDir(), "repository"), t.TempDir()
	if err := initializeTestRepository(t, repository); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.WriteFile(filepath.Join(bundles, releaseindex.SelfhostAsset(arch)), []byte("bundle "+arch), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	signed := func(version string) *metadata.TargetFiles {
		targets, err := metadata.Targets().FromFile(filepath.Join(repository, "metadata", "targets.json"))
		if err != nil {
			t.Fatal(err)
		}
		return targets.Signed.Targets[releaseindex.VersionTargetPath(version)]
	}
	publishTestRelease(t, repository, "2026.12.01.1")
	if err := addTestSelfhost(t, repository, "2026.12.01.1", bundles, "stable"); err != nil {
		t.Fatal(err)
	}
	first := signed("2026.12.01.1")
	if first == nil {
		t.Fatal("the stable version is not signed")
	}
	file, err := os.ReadFile(filepath.Join(bundles, releaseindex.VersionFile))
	if err != nil {
		t.Fatal(err)
	}
	listed, err := releaseindex.ParseVersion(file, releaseRepository(), "2026.12.01.1")
	if err != nil || len(listed.Assets) != len(supportedReleaseTargets())+3 { // pb everywhere, two pbh packages, the app
		t.Fatalf("version file %+v: %v", listed, err)
	}

	if err := publishTestChannel(t, repository, "2026.12.02.1", "next"); err != nil {
		t.Fatal(err)
	}
	if err := addTestSelfhost(t, repository, "2026.12.02.1", bundles, "next"); err != nil {
		t.Fatal(err)
	}
	next, err := os.ReadFile(filepath.Join(bundles, releaseindex.VersionFile))
	if err != nil {
		t.Fatal(err)
	}
	if signed("2026.12.02.1") != nil {
		t.Fatal("a next release counts as stable")
	}
	publishTestRelease(t, repository, "2026.12.02.1")
	if err := addTestSelfhost(t, repository, "2026.12.02.1", bundles, "stable"); err != nil {
		t.Fatal(err)
	}
	if stable, err := os.ReadFile(filepath.Join(bundles, releaseindex.VersionFile)); err != nil || string(stable) != string(next) {
		t.Fatal("the stable publication writes another version file than next released")
	}
	if err := rollout(repository); err != nil {
		t.Fatal(err)
	}
	if got := signed("2026.12.01.1"); got == nil || !reflect.DeepEqual(got.Hashes, first.Hashes) || got.Length != first.Length {
		t.Fatalf("the first version changed: %+v", got)
	}
	if signed("2026.12.02.1") == nil {
		t.Fatal("the second stable version is not signed")
	}
	if err := verifyPublished(repository); err != nil {
		t.Fatal(err)
	}
}

// A version file that does not name exactly the signed pb and the packages beside it is not signed.
func TestVersionFileMustMatchTheRelease(t *testing.T) {
	t.Setenv("PAPERBOAT_TUF_CI", "1")
	repository, bundles := filepath.Join(t.TempDir(), "repository"), t.TempDir()
	if err := initializeTestRepository(t, repository); err != nil {
		t.Fatal(err)
	}
	publishTestRelease(t, repository, "2026.12.01.1")
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.WriteFile(filepath.Join(bundles, releaseindex.SelfhostAsset(arch)), []byte("bundle "+arch), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := addSelfhost(repository, "2026.12.01.1", bundles, "stable"); err == nil {
		t.Fatal("a stable release without its version file was signed")
	}
	app := filepath.Join(t.TempDir(), releaseindex.AndroidAsset)
	if err := os.WriteFile(app, []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeVersionFile(repository, "2026.12.09.1", bundles, app); err == nil {
		t.Fatal("a version whose pb is not signed got a file")
	}
	if err := writeVersionFile(repository, "2026.12.01.1", bundles, app); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundles, releaseindex.SelfhostAsset("arm64")), []byte("another bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := addSelfhost(repository, "2026.12.01.1", bundles, "stable"); err == nil {
		t.Fatal("a version file for another package was signed")
	}
}

func TestTheSignedListIsRefusedBeforeClientsCannotReadIt(t *testing.T) {
	if checkTargetsSize(maxTargetsBytes) != nil || checkTargetsSize(maxTargetsBytes+1) == nil {
		t.Fatal("the limit is not the clients' own")
	}
}
