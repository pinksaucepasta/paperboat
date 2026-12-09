package rootupdate

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// signedBundle exports, with the real bootstrap.ExportUpdateBundle, a .pb-update bundle of release version (pb body for
// this platform) signed by a throwaway TUF root. It links that root in (tufroot.TrustedRoot, as the e2e suite's builds
// do) and points the release host at the repository's server. edit changes the signed index (signedIndex).
func signedBundle(t *testing.T, version string, body []byte, edit func(*releaseindex.Index)) string {
	t.Helper()
	root, files := signedRepository(t, version, body, edit)
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		data, ok := files[request.URL.Path]
		if !ok {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write(data)
	}))
	t.Cleanup(server.Close)
	previousRoot, previousURL := tufroot.TrustedRoot, buildinfo.DefaultReleaseURL
	t.Cleanup(func() { tufroot.TrustedRoot, buildinfo.DefaultReleaseURL = previousRoot, previousURL })
	tufroot.TrustedRoot, buildinfo.DefaultReleaseURL = root, server.URL
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := server.Client()
	base := client.Transport
	client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Hostname() == "github.com" { // the signed download URL of the artifact
			request = request.Clone(request.Context())
			request.URL.Scheme, request.URL.Host = target.Scheme, target.Host
		}
		return base.RoundTrip(request)
	})
	path := filepath.Join(tempDir(t), "release.pb-update")
	if _, err := bootstrap.ExportUpdateBundle(context.Background(), repository, filepath.Join(tempDir(t), "export"), path, client, time.Now()); err != nil {
		t.Fatal(err)
	}
	trustOwner(t, path)
	return path
}

// signedRepository is a consistent-snapshot TUF repository (one key per role) whose only target is the pb body of
// version for this platform, carrying its signed release index, as tools/tuf-repository publishes it.
func signedRepository(t *testing.T, version string, body []byte, edit func(*releaseindex.Index)) ([]byte, map[string][]byte) {
	t.Helper()
	expires := time.Now().UTC().Add(24 * time.Hour)
	root := metadata.Root(expires)
	root.Signed.ConsistentSnapshot = true
	keys := map[string]ed25519.PrivateKey{}
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, err := metadata.KeyFromPublicKey(private.Public())
		if err != nil {
			t.Fatal(err)
		}
		if err := root.Signed.AddKey(key, role); err != nil {
			t.Fatal(err)
		}
		keys[role] = private
	}
	index := signedIndex(t, version, body, edit)
	target := index.Targets[0]
	asset := target.AssetName
	custom, err := json.Marshal(map[string]any{"schema": "paperboat.tuf-asset/v1", "kind": "github-release-asset", "version": version,
		"platform": index.Platform, "architecture": index.Architecture, "format": index.BinaryFormat, "asset_name": asset,
		"repository": target.Repository, "url": target.DownloadURL, "sha256": target.SHA256, "length": target.Length, "release_index": index})
	if err != nil {
		t.Fatal(err)
	}
	info, err := metadata.TargetFile().FromBytes(asset, body, "sha256")
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(custom)
	info.Custom, info.Path = &raw, asset
	targets := metadata.Targets(expires)
	targets.Signed.Targets[asset] = info
	snapshot := metadata.Snapshot(expires)
	snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(1)
	timestamp := metadata.Timestamp(expires)
	timestamp.Signed.Meta["snapshot.json"] = metadata.MetaFile(1)
	for role, value := range map[string]interface {
		Sign(signature.Signer) (*metadata.Signature, error)
	}{"root": root, "targets": targets, "snapshot": snapshot, "timestamp": timestamp} {
		signer, err := signature.LoadSigner(keys[role], crypto.Hash(0))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := value.Sign(signer); err != nil {
			t.Fatal(err)
		}
	}
	encoded := map[string][]byte{}
	for name, value := range map[string]interface{ ToBytes(bool) ([]byte, error) }{"root": root, "targets": targets, "snapshot": snapshot, "timestamp": timestamp} {
		data, err := value.ToBytes(false)
		if err != nil {
			t.Fatal(err)
		}
		encoded[name] = data
	}
	return encoded["root"], map[string][]byte{
		"/tuf/metadata/timestamp.json":                                  encoded["timestamp"],
		"/tuf/metadata/1.snapshot.json":                                 encoded["snapshot"],
		"/tuf/metadata/1.targets.json":                                  encoded["targets"],
		"/tuf/targets/" + target.SHA256 + "." + asset:                   body,
		"/example/paperboat/releases/download/" + version + "/" + asset: body,
	}
}

// signedIndex is a valid signed release index of version whose pb target (this platform) is body, in an active
// rollout; edit changes it before its plan digest is taken.
func signedIndex(t *testing.T, version string, body []byte, edit func(*releaseindex.Index)) releaseindex.Index {
	t.Helper()
	platform, architecture := runtime.GOOS, runtime.GOARCH
	asset := releaseindex.AssetName(platform, architecture)
	format := map[string]string{"linux": "elf", "darwin": "macho", "windows": "pe"}[platform]
	sum := sha256.Sum256(body)
	digest, manifest := hex.EncodeToString(sum[:]), strings.Repeat("b", 64)
	plan, err := releasepolicy.Default(version, manifest, 1, "routine", "release-"+version, []releasepolicy.PlatformTarget{{Platform: platform, Architecture: architecture}})
	if err != nil {
		t.Fatal(err)
	}
	download := "https://github.com/example/paperboat/releases/download/" + version + "/" + asset
	index := releaseindex.Index{
		Schema: releaseindex.SchemaV1, ReleaseID: "rel_" + version, Version: version, Channel: "stable", Severity: "routine",
		CreatedAt: time.Now().UTC(), Platform: platform, Architecture: architecture, BinaryFormat: format,
		Targets:     []releaseindex.Target{{Component: "pb", TargetPath: asset, AssetName: asset, Repository: "example/paperboat", DownloadURL: download, SHA256: digest, Length: int64(len(body)), Platform: platform, Architecture: architecture, BinaryFormat: format}},
		HostdAPIMin: 1, HostdAPIMax: 2, RuntimeAPIMin: 1, RuntimeAPIMax: 2, RolloutPolicyRevision: plan.PolicyRevision,
		ManifestSHA256: manifest, DeploymentPlan: &plan,
	}
	if platform == "windows" {
		compatibility := windowsopenssh.CompatibilityMetadata()
		index.OpenSSHPackageID, index.OpenSSHApprovedVersion = compatibility.PackageID, compatibility.ApprovedVersion
		index.TestedWindowsBuilds, index.Stability, index.NativeTested = compatibility.TestedWindowsBuilds, "stable", true
	}
	if edit != nil {
		edit(&index)
	}
	if index.DeploymentPlanSHA256, err = index.DeploymentPlan.PlanSHA256(); err != nil {
		t.Fatal(err)
	}
	return index
}

// The real signed-proof import, of a garbage file and of a valid bundle, leaves the folder that holds the binary as
// it was and installs the bundled release: the bundle is unpacked in the update state, never beside pb (P7 review:
// the import secures its destination, which refused a 0755 bin folder on Linux and made Program Files\Paperboat\bin
// SYSTEM-only on Windows).
func TestApplySuppliedBundleRealImportLeavesTheBinaryFolderAlone(t *testing.T) {
	h := setup(t, oldVersion)
	body := []byte("bundled official binary")
	valid := signedBundle(t, newVersion, body, nil)
	garbage := filepath.Join(tempDir(t), "garbage.pb-update")
	if err := os.WriteFile(garbage, []byte("not a bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	trustOwner(t, garbage)
	folder := filepath.Dir(h.binary)
	before := folderSecurity(t, folder)
	h.refuse(garbage, false, ErrInvalidSupplied)
	if got := folderSecurity(t, folder); got != before {
		t.Fatalf("a garbage bundle changed the binary's folder from %s to %s", before, got)
	}
	if _, err := New(h.deps).ApplySupplied(context.Background(), valid, false); err != nil {
		t.Fatal(err)
	}
	if got := h.read(h.binary); got != string(body) {
		t.Fatalf("installed binary = %q", got)
	}
	if got := folderSecurity(t, folder); got != before {
		t.Fatalf("installing a bundle changed the binary's folder from %s to %s", before, got)
	}
	if _, err := os.Lstat(filepath.Join(updatePath(tufName), "bundle")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unpacked bundle was left in the update state: %v", err)
	}
	h.waitExit()
}

// A bundle whose own signed index withdraws its release (rollout paused or quarantined, release revoked, its version
// on the revoked list) is refused as withdrawn, even forced, before the binary changes: an offline bundle is no way
// around a withdrawn release.
func TestApplySuppliedBundleRefusesAWithdrawnRelease(t *testing.T) {
	for name, edit := range map[string]func(*releaseindex.Index){
		"paused": func(index *releaseindex.Index) { index.DeploymentPlan.RolloutState = releasepolicy.RolloutStatePaused },
		"quarantined": func(index *releaseindex.Index) {
			index.DeploymentPlan.RolloutState = releasepolicy.RolloutStateQuarantined
		},
		"revoked":          func(index *releaseindex.Index) { index.Revoked = true },
		"revoked versions": func(index *releaseindex.Index) { index.RevokedVersions = []string{index.Version} },
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, oldVersion)
			h.refuse(signedBundle(t, newVersion, []byte("withdrawn binary"), edit), true, ErrReleaseWithdrawn)
		})
	}
}
