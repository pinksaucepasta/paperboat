package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// maxTargetsBytes is what every client reads of targets.json at most (helper/internal/selfupdate, server/internal/releases).
const maxTargetsBytes = 512 << 10

func isVersionTarget(name string) bool { return strings.HasPrefix(name, releaseindex.VersionPrefix) }

func validateVersionTarget(name string, info *metadata.TargetFiles) error {
	if _, ok := releaseindex.VersionFromTargetPath(name); !ok || info == nil || info.Custom == nil {
		return fmt.Errorf("version TUF target %s is invalid", name)
	}
	if _, err := releaseindex.VersionTargetRepository(*info.Custom, info.Length, info.Hashes["sha256"]); err != nil {
		return fmt.Errorf("version TUF target %s is invalid: %w", name, err)
	}
	return nil
}

// signedPB is version's pb on every platform, as the signed targets of either channel name it.
func signedPB(targets map[string]*metadata.TargetFiles, version string) (map[string]releaseindex.VersionAsset, error) {
	assets := map[string]releaseindex.VersionAsset{}
	for _, product := range supportedReleaseTargets() {
		for _, channel := range []string{releaseindex.ChannelStable, releaseindex.ChannelNext} {
			info := targets[releaseindex.TargetPath(channel, product.platform, product.architecture)]
			if info == nil || info.Custom == nil {
				continue
			}
			custom, err := decodeAndValidateAssetTargetCustom(*info.Custom, time.Now().UTC())
			if err != nil {
				return nil, err
			}
			if custom.Version == version {
				assets[custom.AssetName] = releaseindex.VersionAsset{URL: custom.URL, SHA256: custom.SHA256, Length: custom.Length, AuthenticodeSigned: custom.ReleaseIndex.Targets[0].AuthenticodeSigned}
			}
		}
	}
	if len(assets) == 0 {
		return nil, fmt.Errorf("release %s has no signed pb", version)
	}
	return assets, nil
}

func versionAsset(path, tag string) (releaseindex.VersionAsset, error) {
	info, err := metadata.TargetFile().FromFile(path, "sha256")
	if err != nil {
		return releaseindex.VersionAsset{}, fmt.Errorf("release asset %s: %w", filepath.Base(path), err)
	}
	return releaseindex.VersionAsset{URL: releaseindex.DownloadURL(releaseRepository(), tag, filepath.Base(path)), SHA256: hex.EncodeToString(info.Hashes["sha256"]), Length: info.Length}, nil
}

// writeVersionFile writes release.json into artifacts, beside the self-host packages: everything version published. Its bytes
// depend only on the release, so the stable publication writes the same file the next publication released.
func writeVersionFile(repo, version, artifacts, app string) error {
	repo, err := validateRepository(repo, true)
	if err != nil {
		return err
	}
	root, targets, _, _, err := loadSet(repo)
	if err != nil {
		return err
	}
	if err := verifyRoot(root); err != nil {
		return err
	}
	if err := root.VerifyDelegate("targets", targets); err != nil {
		return fmt.Errorf("verify existing targets: %w", err)
	}
	assets, err := signedPB(targets.Signed.Targets, version)
	if err != nil {
		return err
	}
	if filepath.Base(app) != releaseindex.AndroidAsset {
		return fmt.Errorf("the Paperboat app must be a file named %s", releaseindex.AndroidAsset)
	}
	files := map[string]string{app: version}
	for _, arch := range []string{"amd64", "arm64"} {
		files[filepath.Join(artifacts, releaseindex.SelfhostAsset(arch))] = "selfhost-" + version
	}
	for path, tag := range files {
		if assets[filepath.Base(path)], err = versionAsset(path, tag); err != nil {
			return err
		}
	}
	data, err := json.Marshal(releaseindex.Version{Version: version, DataFormat: releaseindex.DataFormat, Assets: assets})
	if err != nil {
		return err
	}
	if _, err := releaseindex.ParseVersion(data, releaseRepository(), version); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(artifacts, releaseindex.VersionFile), data, 0o644)
}

// addVersion signs version's release.json. An entry is written once: a version never changes afterwards.
func addVersion(targets map[string]*metadata.TargetFiles, version, artifacts string) error {
	path := filepath.Join(artifacts, releaseindex.VersionFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the release's version file: %w", err)
	}
	listed, err := releaseindex.ParseVersion(data, releaseRepository(), version)
	if err != nil {
		return err
	}
	wanted, err := signedPB(targets, version)
	if err != nil {
		return err
	}
	for _, arch := range []string{"amd64", "arm64"} {
		name := releaseindex.SelfhostAsset(arch)
		if wanted[name], err = versionAsset(filepath.Join(artifacts, name), "selfhost-"+version); err != nil {
			return err
		}
	}
	if _, ok := listed.Assets[releaseindex.AndroidAsset]; !ok || len(listed.Assets) != len(wanted)+1 {
		return errors.New("the version file does not list exactly this release's assets")
	}
	for name, asset := range wanted {
		if listed.Assets[name] != asset {
			return fmt.Errorf("the version file does not name the signed %s", name)
		}
	}
	info, err := metadata.TargetFile().FromFile(path, "sha256")
	if err != nil {
		return err
	}
	name := releaseindex.VersionTargetPath(version)
	custom, err := json.Marshal(map[string]string{"repository": releaseRepository()})
	if err != nil {
		return err
	}
	raw := json.RawMessage(custom)
	info.Path, info.Custom = name, &raw
	if err := validateVersionTarget(name, info); err != nil {
		return err
	}
	if signed := targets[name]; signed != nil && !bytes.Equal(signed.Hashes["sha256"], info.Hashes["sha256"]) {
		return fmt.Errorf("release %s is already signed with other content", version)
	}
	targets[name] = info
	return nil
}

// checkTargetsSize refuses a list clients would not read, and warns long before that.
func checkTargetsSize(size int) error {
	if size > maxTargetsBytes {
		return fmt.Errorf("the signed list is %d bytes; clients read at most %d", size, maxTargetsBytes)
	}
	if size > maxTargetsBytes*8/10 {
		fmt.Fprintf(os.Stderr, "::warning::the signed release list is %d of at most %d bytes; raise the clients' limit before it is full\n", size, maxTargetsBytes)
	}
	return nil
}
