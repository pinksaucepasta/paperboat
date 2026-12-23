package bootstrap

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

type testTUFRepository struct {
	root  []byte
	files map[string][]byte
}

func newTestTUFRepository(t *testing.T, body []byte, version string, expires time.Time) testTUFRepository {
	return newTestTUFRepositoryFor(t, body, version, expires, runtime.GOOS, runtime.GOARCH, nil)
}

func newTestTUFRepositoryFor(t *testing.T, body []byte, version string, expires time.Time, platform, architecture string, keys map[string]ed25519.PrivateKey, customize ...func(*releasepolicy.Plan)) testTUFRepository {
	return newTestTUFRepositoryForMetadataVersion(t, body, version, expires, platform, architecture, keys, 1, customize...)
}

func newTestTUFRepositoryForMetadataVersion(t *testing.T, body []byte, version string, expires time.Time, platform, architecture string, keys map[string]ed25519.PrivateKey, metadataVersion int64, customize ...func(*releasepolicy.Plan)) testTUFRepository {
	return newTestTUFRepositoryChannels(t, []testChannelRelease{{releaseindex.ChannelStable, version, body, ""}}, expires, platform, architecture, keys, metadataVersion, customize...)
}

// testChannelRelease is one signed pb target: version's body in a release channel. indexChannel, when set, is a
// wrong channel signed into its release index (an invalid target). Without a channel, body is a version's own signed file.
type testChannelRelease struct {
	channel, version string
	body             []byte
	indexChannel     string
}

func newTestTUFRepositoryChannels(t *testing.T, releases []testChannelRelease, expires time.Time, platform, architecture string, keys map[string]ed25519.PrivateKey, metadataVersion int64, customize ...func(*releasepolicy.Plan)) testTUFRepository {
	t.Helper()
	if metadataVersion < 1 {
		t.Fatal("metadata version must be positive")
	}
	if keys == nil {
		keys = map[string]ed25519.PrivateKey{}
	}
	root := metadata.Root(time.Now().UTC().Add(24 * time.Hour))
	root.Signed.Version = metadataVersion
	root.Signed.ConsistentSnapshot = true
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		private := keys[role]
		if len(private) == 0 {
			_, generated, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			private = generated
			keys[role] = private
		}
		key, err := metadata.KeyFromPublicKey(private.Public())
		if err != nil {
			t.Fatal(err)
		}
		if err := root.Signed.AddKey(key, role); err != nil {
			t.Fatal(err)
		}
	}
	targets := metadata.Targets(time.Now().UTC().Add(24 * time.Hour))
	targets.Signed.Version = metadataVersion
	files := map[string][]byte{}
	for _, release := range releases {
		version, body := release.version, release.body
		if release.channel == "" {
			path := releaseindex.VersionTargetPath(version)
			info, err := metadata.TargetFile().FromBytes(path, body, "sha256")
			if err != nil {
				t.Fatal(err)
			}
			raw := json.RawMessage(`{"repository":"example/paperboat"}`)
			info.Custom, info.Path = &raw, path
			targets.Signed.Targets[path] = info
			files["/example/paperboat/releases/download/selfhost-"+version+"/"+releaseindex.VersionFile] = body
			continue
		}
		assetName := releaseindex.AssetName(platform, architecture)
		targetPath := releaseindex.TargetPath(release.channel, platform, architecture)
		info, err := metadata.TargetFile().FromBytes(targetPath, body, "sha256")
		if err != nil {
			t.Fatal(err)
		}
		digestBytes := sha256.Sum256(body)
		format := "elf"
		if platform == "darwin" {
			format = "macho"
		} else if platform == "windows" {
			format = "pe"
		}
		repository := "example/paperboat"
		manifest := strings.Repeat("b", 64)
		plan, err := releasepolicy.Default(version, manifest, 1, "routine", "release-"+version, []releasepolicy.PlatformTarget{{Platform: platform, Architecture: architecture}})
		if err != nil {
			t.Fatal(err)
		}
		for _, apply := range customize {
			apply(&plan)
		}
		planDigest, err := plan.PlanSHA256()
		if err != nil {
			t.Fatal(err)
		}
		index := releaseindex.Index{
			Schema: releaseindex.SchemaV1, ReleaseID: "rel_" + version, Version: version, Channel: release.channel, Severity: "routine",
			CreatedAt: time.Now().UTC(), Platform: platform, Architecture: architecture, BinaryFormat: format,
			Targets:     []releaseindex.Target{{Component: "pb", TargetPath: targetPath, AssetName: assetName, Repository: repository, DownloadURL: "https://github.com/" + repository + "/releases/download/" + version + "/" + assetName, SHA256: hex.EncodeToString(digestBytes[:]), Length: int64(len(body)), Platform: platform, Architecture: architecture, BinaryFormat: format}},
			HostdAPIMin: 1, HostdAPIMax: 2, RuntimeAPIMin: 1, RuntimeAPIMax: 2, RolloutPolicyRevision: plan.PolicyRevision,
			ManifestSHA256: manifest, DeploymentPlanSHA256: planDigest, DeploymentPlan: &plan,
		}
		if platform == "windows" {
			index.OpenSSHPackageID = windowsopenssh.PackageID
			index.OpenSSHApprovedVersion = windowsopenssh.ApprovedVersion
			index.TestedWindowsBuilds = []string{"26100"}
			// This is synthetic signed verifier input, not release qualification evidence.
			index.Stability, index.NativeTested = "stable", true
		}
		if err := index.Validate(time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		if release.indexChannel != "" {
			index.Channel = release.indexChannel
		}
		custom, _ := json.Marshal(tufAssetCustom{Schema: "paperboat.tuf-asset/v1", Kind: "github-release-asset", Version: version, Platform: platform, Architecture: architecture, Format: format, AssetName: assetName, Repository: repository, URL: index.Targets[0].DownloadURL, SHA256: hex.EncodeToString(digestBytes[:]), Length: int64(len(body)), ReleaseIndex: index})
		raw := json.RawMessage(custom)
		info.Custom, info.Path = &raw, targetPath
		targets.Signed.Targets[targetPath] = info
		files["/targets/"+hex.EncodeToString(info.Hashes["sha256"])+"."+targetPath] = body
		files["/"+repository+"/releases/download/"+version+"/"+assetName] = body
	}
	snapshot := metadata.Snapshot(time.Now().UTC().Add(24 * time.Hour))
	snapshot.Signed.Version = metadataVersion
	snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(metadataVersion)
	timestamp := metadata.Timestamp(expires)
	timestamp.Signed.Version = metadataVersion
	timestamp.Signed.Meta["snapshot.json"] = metadata.MetaFile(metadataVersion)
	for _, item := range []struct {
		role  string
		value interface {
			Sign(signature.Signer) (*metadata.Signature, error)
		}
	}{
		{"root", root}, {"targets", targets}, {"snapshot", snapshot}, {"timestamp", timestamp},
	} {
		signer, err := signature.LoadSigner(keys[item.role], crypto.Hash(0))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := item.value.Sign(signer); err != nil {
			t.Fatal(err)
		}
	}
	rootBytes, _ := root.ToBytes(false)
	targetsBytes, _ := targets.ToBytes(false)
	snapshotBytes, _ := snapshot.ToBytes(false)
	timestampBytes, _ := timestamp.ToBytes(false)
	files["/metadata/timestamp.json"] = timestampBytes
	files["/metadata/"+strconv.FormatInt(metadataVersion, 10)+".snapshot.json"] = snapshotBytes
	files["/metadata/"+strconv.FormatInt(metadataVersion, 10)+".targets.json"] = targetsBytes
	return testTUFRepository{root: rootBytes, files: files}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

type transientArtifactError struct{}

func (transientArtifactError) Error() string   { return "temporary TLS handshake timeout" }
func (transientArtifactError) Timeout() bool   { return true }
func (transientArtifactError) Temporary() bool { return true }

func TestArtifactRetryTransportRetriesTransientGET(t *testing.T) {
	calls := 0
	transport := &artifactRetryTransport{base: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet {
			t.Fatalf("method=%s", request.Method)
		}
		if calls < 3 {
			return nil, transientArtifactError{}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header), Request: request}, nil
	}), delays: []time.Duration{0, 0}}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://get.example.test/metadata/timestamp.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusOK || calls != 3 {
		t.Fatalf("response=%v calls=%d err=%v", response, calls, err)
	}
}

func TestArtifactRetryTransportRetriesDialDeadlineWhileRequestIsLive(t *testing.T) {
	calls := 0
	transport := &artifactRetryTransport{base: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header), Request: request}, nil
	}), delays: []time.Duration{0}}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://get.example.test/metadata/timestamp.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusOK || calls != 2 {
		t.Fatalf("response=%v calls=%d err=%v", response, calls, err)
	}
}

func TestArtifactRetryTransportDoesNotRetryWritesOrPermanentTLSFailures(t *testing.T) {
	for _, test := range []struct {
		name   string
		method string
		err    error
	}{
		{name: "write", method: http.MethodPost, err: transientArtifactError{}},
		{name: "certificate", method: http.MethodGet, err: errors.New("x509: certificate signed by unknown authority")},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			transport := &artifactRetryTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, test.err
			}), delays: []time.Duration{0, 0}}
			request, err := http.NewRequestWithContext(context.Background(), test.method, "https://get.example.test/metadata/timestamp.json", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := transport.RoundTrip(request); !errors.Is(err, test.err) || calls != 1 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestArtifactRetryTransportDoesNotRetryMixedOrCyclicFailures(t *testing.T) {
	cycle := &bootstrapCycleFailure{}
	mixed := errors.Join(transientArtifactError{}, errors.New("independent artifact failure"))
	wrappedMixed := &net.OpError{Op: "dial", Net: "tcp", Err: errors.Join(os.ErrDeadlineExceeded, errors.New("independent wrapped artifact failure"))}
	for name, failure := range map[string]error{"mixed": mixed, "cyclic": cycle, "timeout wrapper with mixed cause": wrappedMixed} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			transport := &artifactRetryTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, failure
			}), delays: []time.Duration{0, 0}}
			request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://get.example.test/metadata/timestamp.json", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, gotErr := transport.RoundTrip(request)
			if calls != 1 || gotErr != failure {
				t.Fatalf("calls=%d error identity preserved=%t", calls, gotErr == failure)
			}
		})
	}
}

func TestArtifactRetryTransportPreservesResponseCloseFailure(t *testing.T) {
	closeFailure := errors.New("independent artifact response close failure")
	calls := 0
	transport := &artifactRetryTransport{base: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: &bootstrapTestBody{reader: strings.NewReader("ignored"), closeErr: closeFailure}, Request: request}, transientArtifactError{}
	}), delays: []time.Duration{0, 0}}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://get.example.test/metadata/timestamp.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = transport.RoundTrip(request)
	var timeoutFailure transientArtifactError
	if calls != 1 || !errors.Is(err, closeFailure) || !errors.As(err, &timeoutFailure) {
		t.Fatalf("calls=%d error=%v", calls, err)
	}
}

func TestArtifactRetryTransportStopsWhenRequestIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	transport := &artifactRetryTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, transientArtifactError{}
	}), delays: []time.Duration{time.Hour}}
	time.AfterFunc(time.Millisecond, cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://get.example.test/metadata/timestamp.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(request); !errors.Is(err, context.Canceled) || !errors.Is(err, transientArtifactError{}) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func (r testTUFRepository) server(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, ok := r.files[request.URL.Path]
		if !ok {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = writer.Write(body)
	}))
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := server.Client()
	transport := client.Transport
	client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Hostname() == "github.com" {
			clone := request.Clone(request.Context())
			clonedURL := *request.URL
			clonedURL.Scheme, clonedURL.Host = target.Scheme, target.Host
			clone.URL = &clonedURL
			request = clone
		}
		return transport.RoundTrip(request)
	})
	return server
}

func (r testTUFRepository) releaseIndex(t *testing.T) releaseindex.Index {
	t.Helper()
	for path, body := range r.files {
		if !strings.HasSuffix(path, ".targets.json") {
			continue
		}
		var document struct {
			Signed struct {
				Targets map[string]struct {
					Custom *json.RawMessage `json:"custom"`
				} `json:"targets"`
			} `json:"signed"`
		}
		if json.Unmarshal(body, &document) != nil {
			continue
		}
		info, ok := document.Signed.Targets[releaseindex.AssetName(runtime.GOOS, runtime.GOARCH)]
		if !ok || info.Custom == nil {
			continue
		}
		custom, ok := decodeTUFAssetCustom(*info.Custom)
		if ok {
			return custom.ReleaseIndex
		}
	}
	t.Fatal("test repository has no signed release index")
	return releaseindex.Index{}
}

// fetchVerifiedReleaseComponentWithRoot downloads the pb that index names, as an update does: the version is looked up in the
// signed list again, and a list that no longer names exactly it is refused.
func fetchVerifiedReleaseComponentWithRoot(ctx context.Context, repositoryURL, stateDirectory string, index releaseindex.Index, component string, httpClient *http.Client, now time.Time, root []byte, platform, architecture string) (string, error) {
	target, ok := index.Component(component)
	if component != "pb" {
		return "", ErrArtifactTarget
	}
	if !ok || index.Validate(now) != nil || index.Platform != platform || index.Architecture != architecture {
		return "", ErrArtifactMismatch
	}
	found, err := fetchVerifiedVersion(ctx, repositoryURL, stateDirectory, index.Version, false, httpClient, now, root, platform, architecture)
	if errors.Is(err, ErrVersionUnknown) || err == nil && (found.Asset.SHA256 != target.SHA256 || found.Asset.Length != target.Length || found.Asset.URL != target.DownloadURL) {
		return "", ErrArtifactMismatch
	}
	if err != nil {
		return "", err
	}
	return downloadVerifiedVersion(ctx, repositoryURL, stateDirectory, found, httpClient, platform, architecture)
}

func fetchVerifiedReleaseComponent(ctx context.Context, repositoryURL, stateDirectory string, index releaseindex.Index, component string, httpClient *http.Client, now time.Time, platform, architecture string) (string, error) {
	return fetchVerifiedReleaseComponentWithRoot(ctx, repositoryURL, stateDirectory, index, component, httpClient, now, tufroot.TrustedRoot, platform, architecture)
}

func fetchVerifiedTestComponent(t *testing.T, ctx context.Context, repository testTUFRepository, repositoryURL, stateDirectory string, client *http.Client, root []byte) (string, error) {
	t.Helper()
	index := repository.releaseIndex(t)
	return fetchVerifiedReleaseComponentWithRoot(ctx, repositoryURL, stateDirectory, index, "pb", client, time.Now().UTC(), root, runtime.GOOS, runtime.GOARCH)
}

func checkArtifactFileMode(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("artifact file info=%v err=%v", info, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("artifact file mode=%v, want 0700", info.Mode().Perm())
	}
}

func TestFetchVerifiedArtifactThroughTUF(t *testing.T) {
	body := []byte("verified pb binary")
	repository := newTestTUFRepository(t, body, "2026.08.07.1", time.Now().UTC().Add(time.Hour))
	server := repository.server(t)
	defer server.Close()
	path, err := fetchVerifiedTestComponent(t, context.Background(), repository, server.URL, filepath.Join(t.TempDir(), "tuf"), server.Client(), repository.root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(body) {
		t.Fatalf("artifact=%q err=%v", got, err)
	}
	checkArtifactFileMode(t, path)
}

func TestFetchVerifiedArtifactRetriesTransientMetadataAndAssetConnections(t *testing.T) {
	body := []byte("verified pb binary")
	repository := newTestTUFRepository(t, body, "2026.08.28.1", time.Now().UTC().Add(time.Hour))
	server := repository.server(t)
	defer server.Close()
	client := server.Client()
	base := client.Transport
	calls := map[string]int{}
	client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		key := ""
		switch {
		case request.URL.Path == "/metadata/timestamp.json":
			key = "metadata"
		case request.URL.Hostname() == "github.com":
			key = "asset"
		}
		if key != "" {
			calls[key]++
			if calls[key] == 1 {
				return nil, transientArtifactError{}
			}
		}
		return base.RoundTrip(request)
	})
	path, err := fetchVerifiedTestComponent(t, context.Background(), repository, server.URL, filepath.Join(t.TempDir(), "tuf"), client, repository.root)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(body) || calls["metadata"] != 2 || calls["asset"] != 2 {
		t.Fatalf("artifact=%q metadata_calls=%d asset_calls=%d err=%v", got, calls["metadata"], calls["asset"], err)
	}
}

func TestFetchVerifiedArtifactRejectsTargetMismatch(t *testing.T) {
	repository := newTestTUFRepository(t, []byte("expected"), "2026.08.07.1", time.Now().UTC().Add(time.Hour))
	for path := range repository.files {
		if strings.Contains(path, "/releases/download/") {
			repository.files[path] = []byte("tampered")
		}
	}
	server := repository.server(t)
	defer server.Close()
	if _, err := fetchVerifiedTestComponent(t, context.Background(), repository, server.URL, filepath.Join(t.TempDir(), "tuf"), server.Client(), repository.root); err == nil {
		t.Fatal("tampered target was accepted")
	}
}

func TestFetchVerifiedArtifactRejectsExpiredTimestampAndWrongVersion(t *testing.T) {
	repository := newTestTUFRepository(t, []byte("pb"), "2026.08.07.1", time.Now().UTC().Add(-time.Minute))
	server := repository.server(t)
	defer server.Close()
	if _, err := fetchVerifiedTestComponent(t, context.Background(), repository, server.URL, filepath.Join(t.TempDir(), "expired-tuf"), server.Client(), repository.root); err == nil {
		t.Fatal("expired timestamp was accepted")
	}
	repository = newTestTUFRepository(t, []byte("pb"), "2026.08.07.1", time.Now().UTC().Add(time.Hour))
	server = repository.server(t)
	defer server.Close()
	wrongVersion := repository.releaseIndex(t)
	wrongVersion.Version = "2026.08.08.1"
	wrongVersion.ReleaseID = "rel_2026.08.08.1"
	if _, err := fetchVerifiedReleaseComponentWithRoot(context.Background(), server.URL, filepath.Join(t.TempDir(), "wrong-version-tuf"), wrongVersion, "pb", server.Client(), time.Now().UTC(), repository.root, runtime.GOOS, runtime.GOARCH); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("wrong version error=%v", err)
	}
}

func TestReleaseIndexDiscoveryRejectsUnsignedTargetSelectionInputs(t *testing.T) {
	state := filepath.Join(t.TempDir(), "tuf")
	for _, repository := range []string{
		"http://releases.example.test", "https://user@releases.example.test",
		"https://releases.example.test?target=attacker", "https://releases.example.test/#fragment",
	} {
		if _, err := fetchVerifiedReleaseIndex(context.Background(), repository, state, nil, time.Now().UTC(), runtime.GOOS, runtime.GOARCH); !errors.Is(err, ErrArtifactTarget) {
			t.Fatalf("repository=%q error=%v", repository, err)
		}
	}
}

func TestFetchVerifiedReleaseComponentRejectsMissingTargetMetadata(t *testing.T) {
	repository := newTestReleaseComponentRepositoryWithoutTargets(t)
	server := repository.server(t)
	defer server.Close()

	now := time.Now().UTC()
	index := testLinuxReleaseIndex()
	if _, err := fetchVerifiedReleaseComponentWithRoot(context.Background(), server.URL, filepath.Join(t.TempDir(), "tuf"), index, "pb", server.Client(), now, repository.root, "linux", "amd64"); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("missing signed target metadata error=%v", err)
	}
}

func newTestReleaseComponentRepositoryWithoutTargets(t *testing.T) testTUFRepository {
	t.Helper()
	keys := map[string]ed25519.PrivateKey{}
	root := metadata.Root(time.Now().UTC().Add(24 * time.Hour))
	root.Signed.ConsistentSnapshot = true
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		keys[role] = private
		key, err := metadata.KeyFromPublicKey(private.Public())
		if err != nil {
			t.Fatal(err)
		}
		if err := root.Signed.AddKey(key, role); err != nil {
			t.Fatal(err)
		}
	}
	targets := metadata.Targets(time.Now().UTC().Add(24 * time.Hour))
	snapshot := metadata.Snapshot(time.Now().UTC().Add(24 * time.Hour))
	snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(1)
	timestamp := metadata.Timestamp(time.Now().UTC().Add(time.Hour))
	timestamp.Signed.Meta["snapshot.json"] = metadata.MetaFile(1)
	for _, item := range []struct {
		role  string
		value interface {
			Sign(signature.Signer) (*metadata.Signature, error)
		}
	}{
		{"root", root}, {"targets", targets}, {"snapshot", snapshot}, {"timestamp", timestamp},
	} {
		signer, err := signature.LoadSigner(keys[item.role], crypto.Hash(0))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := item.value.Sign(signer); err != nil {
			t.Fatal(err)
		}
	}
	rootBytes, err := root.ToBytes(false)
	if err != nil {
		t.Fatal(err)
	}
	targetsBytes, err := targets.ToBytes(false)
	if err != nil {
		t.Fatal(err)
	}
	snapshotBytes, err := snapshot.ToBytes(false)
	if err != nil {
		t.Fatal(err)
	}
	timestampBytes, err := timestamp.ToBytes(false)
	if err != nil {
		t.Fatal(err)
	}
	return testTUFRepository{root: rootBytes, files: map[string][]byte{
		"/metadata/timestamp.json":  timestampBytes,
		"/metadata/1.snapshot.json": snapshotBytes,
		"/metadata/1.targets.json":  targetsBytes,
	}}
}

func testLinuxReleaseIndex() releaseindex.Index {
	name := releaseindex.AssetName("linux", "amd64")
	targets := []releaseindex.Target{{Component: "pb", TargetPath: name, AssetName: name, Repository: "example/paperboat", DownloadURL: "https://github.com/example/paperboat/releases/download/2026.08.22.22/" + name, SHA256: fmt.Sprintf("%064x", 1), Length: 1, Platform: "linux", Architecture: "amd64", BinaryFormat: "elf"}}
	manifest := strings.Repeat("b", 64)
	plan, err := releasepolicy.Default("2026.08.22.22", manifest, 1, "routine", "release-2026.08.22.22", []releasepolicy.PlatformTarget{{Platform: "linux", Architecture: "amd64"}})
	if err != nil {
		panic(err)
	}
	planDigest, err := plan.PlanSHA256()
	if err != nil {
		panic(err)
	}
	return releaseindex.Index{
		Schema: releaseindex.SchemaV1, ReleaseID: "rel_2026.08.22.22", Version: "2026.08.22.22", Channel: "stable", Severity: "routine",
		CreatedAt: time.Now().UTC(), Platform: "linux", Architecture: "amd64", BinaryFormat: "elf", Targets: targets,
		HostdAPIMin: 1, HostdAPIMax: 2, RuntimeAPIMin: 1, RuntimeAPIMax: 2, RolloutPolicyRevision: plan.PolicyRevision,
		ManifestSHA256: manifest, DeploymentPlanSHA256: planDigest, DeploymentPlan: &plan,
	}
}

// Exercise real TLS response bodies: transport remapping only directs the
// immutable GitHub URL to this isolated test origin.
func TestGitHubArtifactBodyDeadlineIntegrityAndCleanup(t *testing.T) {
	for _, mode := range []string{"valid", "wrong_bytes", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			body := []byte("signed artifact bytes")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				if mode == "cancel" {
					_, _ = w.Write(body[:1])
					w.(http.Flusher).Flush()
					cancel()
					<-r.Context().Done()
					return
				}
				if mode == "wrong_bytes" {
					body = []byte("wrong! artifact bytes")
				}
				_, _ = w.Write(body)
			}))
			defer server.Close()
			endpoint, _ := url.Parse(server.URL)
			client := server.Client()
			client.Timeout = 2 * time.Minute
			transport := client.Transport
			client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				deadline, ok := r.Context().Deadline()
				if !ok || time.Until(deadline) < 4*time.Minute || time.Until(deadline) > 5*time.Minute {
					t.Errorf("artifact deadline inherited metadata limit: %v", deadline)
				}
				clone := r.Clone(r.Context())
				u := *r.URL
				u.Host = endpoint.Host
				clone.URL = &u
				return transport.RoundTrip(clone)
			})
			digest := sha256.Sum256(body)
			directory := filepath.Join(t.TempDir(), "artifacts")
			path, err := downloadVerifiedGitHubAsset(ctx, client, "https://github.com/owner/repo/releases/download/2026.09.30.13/pb-linux-amd64", directory, "pb-linux-amd64", int64(len(body)), digest[:])
			switch mode {
			case "valid":
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(path)
				if err != nil || string(got) != string(body) {
					t.Fatalf("body=%q err=%v", got, err)
				}
			case "wrong_bytes":
				if !errors.Is(err, ErrArtifactMismatch) {
					t.Fatalf("error=%v", err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrArtifactMismatch) {
					t.Fatalf("error=%v", err)
				}
			}
			entries, err := os.ReadDir(directory)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".pb-download-") {
					t.Fatalf("partial artifact retained: %s", entry.Name())
				}
			}
			if mode != "valid" && len(entries) != 0 {
				t.Fatalf("failed artifact committed: %v", entries)
			}
		})
	}
}

// fetchVerifiedReleaseIndex is this platform's signed index alone.
func fetchVerifiedReleaseIndex(ctx context.Context, repositoryURL, stateDirectory string, httpClient *http.Client, now time.Time, platform, architecture string) (releaseindex.Index, error) {
	_, index, err := openVerifiedList(ctx, repositoryURL, stateDirectory, httpClient, now, tufroot.TrustedRoot, platform, architecture)
	return index, err
}
