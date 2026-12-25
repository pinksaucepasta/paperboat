// Package releaseindex validates the signed, fixed-name TUF release selector of each release channel.
package releaseindex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

const SchemaV1 = "paperboat.release-index/v1"

var ErrInvalid = errors.New("signed release index is invalid")
var versionPattern = lazyre.New(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[0-9]+$`)
var dependencyVersionPattern = lazyre.New(`^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)
var valuePattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:+/-]{0,127}$`)
var repositoryPattern = lazyre.New(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

type Index struct {
	Schema                 string              `json:"schema"`
	ReleaseID              string              `json:"release_id"`
	Version                string              `json:"version"`
	Channel                string              `json:"channel"`
	Severity               string              `json:"severity"`
	CreatedAt              time.Time           `json:"created_at"`
	Platform               string              `json:"platform"`
	Architecture           string              `json:"architecture"`
	BinaryFormat           string              `json:"binary_format"`
	Targets                []Target            `json:"targets"`
	HostdAPIMin            uint16              `json:"hostd_api_min"`
	HostdAPIMax            uint16              `json:"hostd_api_max"`
	RuntimeAPIMin          uint16              `json:"runtime_api_min"`
	RuntimeAPIMax          uint16              `json:"runtime_api_max"`
	MinimumVersion         string              `json:"minimum_permitted_version,omitempty"`
	RevokedVersions        []string            `json:"revoked_versions,omitempty"`
	RolloutPolicyRevision  uint64              `json:"rollout_policy_revision"`
	SupervisorMaintenance  bool                `json:"supervisor_maintenance_required"`
	ManifestSHA256         string              `json:"manifest_sha256"`
	DeploymentPlanSHA256   string              `json:"deployment_plan_sha256"`
	DeploymentPlan         *releasepolicy.Plan `json:"deployment_plan"`
	Revoked                bool                `json:"revoked,omitempty"`
	Stability              string              `json:"stability,omitempty"`
	NativeTested           bool                `json:"native_tested,omitempty"`
	TestedWindowsBuilds    []string            `json:"tested_windows_builds,omitempty"`
	OpenSSHPackageID       string              `json:"openssh_package_id,omitempty"`
	OpenSSHApprovedVersion string              `json:"openssh_approved_version,omitempty"`
}

type Target struct {
	Component    string `json:"component"`
	TargetPath   string `json:"target_path"`
	AssetName    string `json:"asset_name"`
	Repository   string `json:"repository"`
	DownloadURL  string `json:"download_url"`
	SHA256       string `json:"sha256"`
	Length       int64  `json:"length"`
	Platform     string `json:"platform"`
	Architecture string `json:"architecture"`
	BinaryFormat string `json:"binary_format"`
	// AuthenticodeSigned is set by the release workflow once the Windows binary carries the publisher's signature;
	// clients then require it (nativesignature.VerifyRelease). Unset, the TUF digest alone is the trust root.
	AuthenticodeSigned bool `json:"authenticode_signed,omitempty"`
}

// indexDecodeFailure keeps native reader and JSON parser causes available to
// the owning publisher/runtime without exporting private metadata in prose.
type indexDecodeFailure struct{ cause error }

func (indexDecodeFailure) Error() string     { return "signed release index is invalid" }
func (e indexDecodeFailure) Unwrap() []error { return []error{ErrInvalid, e.cause} }

// DecodePublished reads an index as its publisher and the server check it: strictly, because
// released updaters before the tolerant Decode (2026.11.16.2 and older) refuse unknown fields.
func DecodePublished(reader io.Reader, now time.Time) (Index, error) {
	return decode(reader, now, true)
}

func decode(reader io.Reader, now time.Time, strict bool) (Index, error) {
	if reader == nil {
		return Index{}, ErrInvalid
	}
	const maxBytes = 64 << 10
	body, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return Index{}, indexDecodeFailure{cause: err}
	}
	if len(body) > maxBytes {
		return Index{}, ErrInvalid
	}
	// Unknown fields are ignored, as TUF does with unrecognized metadata fields: a released updater
	// must read every later index. Enum values (severity, rollout state, triggers) stay checked, so the
	// publisher adds a value only once the update floor has passed every release that lacks it.
	decoder := json.NewDecoder(bytes.NewReader(body))
	if strict {
		decoder.DisallowUnknownFields()
	}
	var index Index
	if err := decoder.Decode(&index); err != nil {
		return Index{}, indexDecodeFailure{cause: err}
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Index{}, ErrInvalid
		}
		return Index{}, indexDecodeFailure{cause: err}
	}
	if err := index.Validate(now); err != nil {
		return Index{}, err
	}
	return index, nil
}

func (i Index) Validate(now time.Time) error {
	if i.Schema != SchemaV1 || i.ReleaseID != "rel_"+i.Version || !versionPattern.MatchString(i.Version) || i.Channel != ChannelStable && i.Channel != ChannelNext || i.CreatedAt.IsZero() || i.RolloutPolicyRevision == 0 {
		return ErrInvalid
	}
	if i.Severity != "routine" && i.Severity != "security" && i.Severity != "critical" {
		return ErrInvalid
	}
	if !validPlatform(i.Platform, i.Architecture, i.BinaryFormat) || i.HostdAPIMin == 0 || i.HostdAPIMin > i.HostdAPIMax || i.RuntimeAPIMin == 0 || i.RuntimeAPIMin > i.RuntimeAPIMax {
		return ErrInvalid
	}
	if i.Platform == "windows" {
		if i.OpenSSHPackageID != "Microsoft.OpenSSH.Preview" || !dependencyVersionPattern.MatchString(i.OpenSSHApprovedVersion) || len(i.TestedWindowsBuilds) == 0 || len(i.TestedWindowsBuilds) > 16 {
			return ErrInvalid
		}
		for _, build := range i.TestedWindowsBuilds {
			if !valuePattern.MatchString(build) {
				return ErrInvalid
			}
		}
		if i.Stability != "stable" || !i.NativeTested {
			return ErrInvalid
		}
	} else if i.Stability != "" || i.NativeTested || len(i.TestedWindowsBuilds) != 0 || i.OpenSSHPackageID != "" || i.OpenSSHApprovedVersion != "" {
		return ErrInvalid
	}
	if i.MinimumVersion != "" && !releasepolicy.IsVersion(i.MinimumVersion) {
		return ErrInvalid
	}
	revoked := map[string]bool{}
	for _, version := range i.RevokedVersions {
		if !versionPattern.MatchString(version) || revoked[version] {
			return ErrInvalid
		}
		revoked[version] = true
	}
	if len(i.Targets) != 1 {
		return ErrInvalid
	}
	target := i.Targets[0]
	assetName := AssetName(i.Platform, i.Architecture)
	if target.AuthenticodeSigned && i.Platform != "windows" {
		return ErrInvalid
	}
	if target.Component != "pb" || target.TargetPath != TargetPath(i.Channel, i.Platform, i.Architecture) || target.AssetName != assetName || !validRepository(target.Repository) || target.Platform != i.Platform || target.Architecture != i.Architecture || target.BinaryFormat != i.BinaryFormat || target.Length < 1 || target.Length > 512<<20 || len(target.SHA256) != sha256.Size*2 || !lowerHex(target.SHA256) || !ValidDownloadURL(target.DownloadURL, target.Repository, i.Version, assetName) {
		return ErrInvalid
	}
	if now.IsZero() || i.CreatedAt.After(now.Add(5*time.Minute)) || !releasepolicy.IsDigest(i.ManifestSHA256) || !releasepolicy.IsDigest(i.DeploymentPlanSHA256) || i.DeploymentPlan == nil || i.DeploymentPlan.ValidateAgainst(i.Version, i.ManifestSHA256) != nil || i.RolloutPolicyRevision != i.DeploymentPlan.PolicyRevision || i.Severity != i.DeploymentPlan.Severity {
		return ErrInvalid
	}
	planDigest, err := i.DeploymentPlan.PlanSHA256()
	if err != nil || planDigest != i.DeploymentPlanSHA256 {
		return ErrInvalid
	}
	if !i.DeploymentPlan.SupportsPlatform(i.Platform, i.Architecture) {
		return ErrInvalid
	}
	return nil
}

// Release channels. A release is signed into next (targets under NextPrefix) once it is released, and into stable
// (today's target names) only after our own rollout is green. Clients pick with Channel; the server and pbh ignore
// next unless the machine is routed to it.
const (
	ChannelStable = "stable"
	ChannelNext   = "next"
	NextPrefix    = ChannelNext + "/"
)

// Channel is this process's release channel: next only when its route (httptransport.CurrentRoute: the environment,
// else the machine's `pb config set route`) is next. The route, not the server that answers, decides it, so a machine
// sent to the new server by the rollout's traffic split stays on stable.
func Channel() string {
	if route, _ := httptransport.CurrentRoute(); route == ChannelNext {
		return ChannelNext
	}
	return ChannelStable
}

// TargetPath is the signed TUF target name of a platform's pb in channel.
func TargetPath(channel, platform, architecture string) string {
	if channel == ChannelNext {
		return NextPrefix + AssetName(platform, architecture)
	}
	return AssetName(platform, architecture)
}

// EligibilityInput contains the live values used to select a release. The
// failure domain is deliberately required and must come from a current
// host-local observation; callers cannot use a wildcard or omit it.
type EligibilityInput struct {
	MachineID     string
	Platform      string
	Architecture  string
	FailureDomain string
	Now           time.Time
	BypassCohort  bool
	Deferral      *releasepolicy.Deferral
}

// EligibleFor applies every runtime safety gate. Manual selection bypasses
// only cohort wave timing. Rollout state, revocation, minimum-version,
// platform/architecture, exact failure-domain matching, and active deferrals
// remain mandatory.
func (i Index) EligibleFor(input EligibilityInput) bool {
	if i.Validate(input.Now) != nil || !releasepolicy.IsIdentifier(input.MachineID) || input.Platform != i.Platform || input.Architecture != i.Architecture || !releasepolicy.IsPlatform(input.Platform, input.Architecture) || !releasepolicy.IsIdentifier(input.FailureDomain) || input.Now.Before(i.CreatedAt) || i.Revoked || versionRevoked(i.Version, i.RevokedVersions) || i.MinimumVersion != "" && compareVersion(i.Version, i.MinimumVersion) < 0 || i.DeploymentPlan.RolloutState != releasepolicy.RolloutStateActive {
		return false
	}
	if input.Deferral != nil {
		active, err := i.DeploymentPlan.DeferralActive(*input.Deferral, input.Now)
		if err != nil || active {
			return false
		}
	}
	var cohort string
	var eligible bool
	if input.BypassCohort {
		cohort, eligible = i.DeploymentPlan.CohortForManual(input.MachineID, input.Platform, input.Architecture, input.FailureDomain)
	} else {
		cohort, eligible = i.DeploymentPlan.CohortFor(input.MachineID, input.Platform, input.Architecture, input.FailureDomain, input.Now.Sub(i.CreatedAt))
	}
	return cohort != "" && eligible
}

func versionRevoked(version string, revoked []string) bool {
	for _, candidate := range revoked {
		if candidate == version {
			return true
		}
	}
	return false
}

// Permits reports whether version may still be installed: not withdrawn, and not below the oldest permitted one. The index of the
// newest release says it for every older one too.
func (i Index) Permits(version string) bool {
	if i.Version == version && (i.Revoked || i.DeploymentPlan != nil && i.DeploymentPlan.RolloutState == releasepolicy.RolloutStateQuarantined) {
		return false
	}
	return !versionRevoked(version, i.RevokedVersions) && (i.MinimumVersion == "" || compareVersion(version, i.MinimumVersion) >= 0)
}

// Eligible is retained as a strict compatibility wrapper. Without a live
// failure-domain observation it always refuses selection, preventing old
// callers from silently reverting to wildcard eligibility.
func (i Index) Eligible(machineID string, now time.Time, bypassCohort bool) bool {
	return i.EligibleFor(EligibilityInput{MachineID: machineID, Platform: i.Platform, Architecture: i.Architecture, FailureDomain: "", Now: now, BypassCohort: bypassCohort})
}

func (i Index) Component(name string) (Target, bool) {
	for _, target := range i.Targets {
		if target.Component == name {
			return target, true
		}
	}
	return Target{}, false
}

// AvailableForNewInstall applies signed global release controls before a
// machine identity exists. Cohort and failure-domain gates belong to updates
// of enrolled machines; they cannot select a first-install artifact.
func (i Index) AvailableForNewInstall(now time.Time) bool {
	if i.Validate(now) != nil || i.Revoked || versionRevoked(i.Version, i.RevokedVersions) || i.DeploymentPlan.RolloutState != releasepolicy.RolloutStateActive || now.Before(i.CreatedAt) {
		return false
	}
	return i.MinimumVersion == "" || compareVersion(i.Version, i.MinimumVersion) >= 0
}

func validPlatform(platform, arch, format string) bool {
	if arch != "amd64" && arch != "arm64" {
		return false
	}
	return platform == "linux" && format == "elf" || platform == "darwin" && format == "macho" || platform == "windows" && format == "pe"
}

// AssetName is the only public release asset naming rule. A platform has one
// immutable artifact and the installed pb executable contains every role.
func AssetName(platform, architecture string) string {
	name := "pb-" + platform + "-" + architecture
	if platform == "windows" {
		name += ".exe"
	}
	return name
}

// DownloadURL is the immutable GitHub release asset URL of one asset.
func DownloadURL(repository, version, assetName string) string {
	return "https://" + DownloadHost + "/" + repository + "/releases/download/" + version + "/" + assetName
}

// ValidDownloadURL binds a signed target to an immutable GitHub release asset.
// No server-hosted target or mutable latest/download endpoint is accepted.
func ValidDownloadURL(raw, repository, version, assetName string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && validRepository(repository) && raw == DownloadURL(repository, version, assetName) && parsed.Scheme == "https" && parsed.Host == DownloadHost && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "" && parsed.Path == "/"+repository+"/releases/download/"+version+"/"+assetName
}

func validRepository(value string) bool {
	return repositoryPattern.MatchString(value)
}

// Newer reports whether release version left is newer than right (both validated by Index.Validate).
func Newer(left, right string) bool { return compareVersion(left, right) > 0 }

func compareVersion(left, right string) int {
	lhs, rhs := strings.Split(left, "."), strings.Split(right, ".")
	if len(lhs) != 4 || len(rhs) != 4 {
		return 0
	}
	for index := range lhs {
		// Release counters are decimal strings with no numeric upper bound.
		// Length then lexical ordering avoids wrapping an authenticated minimum.
		leftValue, rightValue := strings.TrimLeft(lhs[index], "0"), strings.TrimLeft(rhs[index], "0")
		if len(leftValue) < len(rightValue) {
			return -1
		}
		if len(leftValue) > len(rightValue) {
			return 1
		}
		if leftValue < rightValue {
			return -1
		}
		if leftValue > rightValue {
			return 1
		}
	}
	return 0
}
func lowerHex(value string) bool {
	_, err := hex.DecodeString(value)
	return err == nil && value == strings.ToLower(value)
}

// ImagesFile is the file in the signed self-host bundle that names the container images of its version.
const ImagesFile = "images.json"

// Images are the container images of one release, by part ("server", "server-ee", "console", "admin", "edge", "relay" and the
// images of others that pbh runs): each the image with its sha256 digest, never a tag alone. pbh runs only these.
type Images struct {
	Version string            `json:"version"`
	Images  map[string]string `json:"images"`
}

// imagePattern is an image pinned to its content: name[:tag]@sha256:<digest>. The tag is only for people; Docker pulls the digest.
var imagePattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,255}@sha256:[0-9a-f]{64}$`)

// ParseImages reads the images.json of version. A list of another version, or one image without its digest, refuses the whole list.
func ParseImages(data []byte, version string) (Images, error) {
	var list Images
	if len(data) > 64<<10 || json.Unmarshal(data, &list) != nil || len(list.Images) == 0 {
		return Images{}, errors.New("the release's image list is not valid")
	}
	if list.Version != version {
		return Images{}, fmt.Errorf("the image list is of release %q, not %q", list.Version, version)
	}
	for part, image := range list.Images {
		if !imagePattern.MatchString(image) {
			return Images{}, fmt.Errorf("the release's image list names %q without its sha256 digest", part)
		}
	}
	return list, nil
}
