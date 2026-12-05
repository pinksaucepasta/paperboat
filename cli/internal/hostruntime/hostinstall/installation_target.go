//go:build linux || darwin || windows

package hostinstall

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// InstallationTarget is local update metadata, independent of enrollment.
// Custom installations retain only their inspected source identity.
func InstallationTarget(source installsource.Source) bootstrap.ArtifactTarget {
	if source.Distribution != installsource.Official {
		return bootstrap.ArtifactTarget{}
	}
	repository, _ := buildinfo.ReleaseRepository()
	return bootstrap.ArtifactTarget{Schema: bootstrap.ArtifactTargetSchemaV1,
		Kind: bootstrap.ArtifactKindPB, Version: source.Version, Platform: source.Platform,
		Architecture: source.Architecture, RepositoryURL: repository,
		TargetPath: releaseindex.AssetName(source.Platform, source.Architecture)}
}

// RetargetInstallation points the installed descriptor at source. An install that came from a custom
// (canary or dev) build has no descriptor, so an official build installed over it gets a fresh one.
func RetargetInstallation(previous bootstrap.ArtifactTarget, source installsource.Source) bootstrap.ArtifactTarget {
	if previous.Schema == "" {
		return InstallationTarget(source)
	}
	previous.Version = source.Version
	return previous
}
