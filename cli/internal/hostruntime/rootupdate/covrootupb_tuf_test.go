package rootupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
)

const covRootUpBVersion = "2026.12.11.7"

// covRootUpBSource serves a signed repository (signedRepository, as signedBundle
// does) over a TLS test origin and links its throwaway TUF root in for the test.
func covRootUpBSource(t *testing.T, body []byte, edit func(*releaseindex.Index)) TUFSource {
	t.Helper()
	root, files := signedRepository(t, covRootUpBVersion, body, edit)
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		data, ok := files[request.URL.Path]
		if !ok {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write(data)
	}))
	t.Cleanup(server.Close)
	previousRoot := tufroot.TrustedRoot
	t.Cleanup(func() { tufroot.TrustedRoot = previousRoot })
	tufroot.TrustedRoot = root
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
	return TUFSource{
		RepositoryURL: server.URL + "/tuf",
		StateRoot:     filepath.Join(tempDir(t), "state"),
		MachineID:     "machine_1",
		HTTP:          client,
		Deferral:      deferralFunc(noDeferral),
	}
}

func covRootUpBRelease(t *testing.T, source TUFSource) Release {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, found, err := source.ResolveManual(ctx, covRootUpBVersion)
	if err != nil || !found {
		t.Fatalf("manual resolve: release=%+v found=%v err=%v", release, found, err)
	}
	return release
}

// A release whose only cohort wave starts in an hour is not selected automatically, but a manual
// check bypasses the signed cohort delay and selects exactly it.
func TestCovRootUpBResolveCohortDelayBlocksAutomaticButNotManual(t *testing.T) {
	body := []byte("covRootUpB delayed cohort binary")
	source := covRootUpBSource(t, body, func(index *releaseindex.Index) {
		index.DeploymentPlan.Cohorts = []releasepolicy.Cohort{
			{Name: "canary", Platform: index.Platform, Architecture: index.Architecture, FailureDomain: "*", Percentage: 0, StartAfterSecs: 0, MaxConcurrent: 1},
			{Name: "general", Platform: index.Platform, Architecture: index.Architecture, FailureDomain: "*", Percentage: 100, StartAfterSecs: 3600, MaxConcurrent: 100},
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, found, err := source.Resolve(ctx, covRootUpBVersion)
	if err != nil || found || release != (Release{}) {
		t.Fatalf("automatic resolve during cohort delay: release=%+v found=%v err=%v, want not found without error", release, found, err)
	}
	release, found, err = source.ResolveManual(ctx, covRootUpBVersion)
	sum := sha256.Sum256(body)
	want := Release{Version: covRootUpBVersion, SHA256: hex.EncodeToString(sum[:]), Length: int64(len(body)), Platform: runtime.GOOS, Architecture: runtime.GOARCH, ManifestSHA256: strings.Repeat("b", 64)}
	if err != nil || !found || release != want {
		t.Fatalf("manual resolve bypassing cohort delay: release=%+v found=%v err=%v, want %+v", release, found, err, want)
	}
}

// An index naming no pb component is refused by the verified-index fetch before
// resolve can select anything: resolve propagates that refusal, found=false.
func TestCovRootUpBResolveMissingPBComponentFailsClosed(t *testing.T) {
	source := covRootUpBSource(t, []byte("covRootUpB missing component binary"), func(index *releaseindex.Index) {
		index.Targets[0].Component = "hostd"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, found, err := source.ResolveManual(ctx, covRootUpBVersion)
	if found || release != (Release{}) || !errors.Is(err, bootstrap.ErrArtifactMismatch) || errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("resolve of an index without a pb component: release=%+v found=%v err=%v, want not found with %v", release, found, err, bootstrap.ErrArtifactMismatch)
	}
}

func TestCovRootUpBFetchReturnsPublishedBytes(t *testing.T) {
	body := []byte("covRootUpB published binary")
	source := covRootUpBSource(t, body, nil)
	release := covRootUpBRelease(t, source)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reader, err := source.Fetch(ctx, release)
	if err != nil || reader == nil {
		t.Fatalf("fetch of the resolved release: reader=%v err=%v", reader, err)
	}
	got, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || !bytes.Equal(got, body) {
		t.Fatalf("fetched bytes=%q readErr=%v closeErr=%v, want %q", got, readErr, closeErr, body)
	}
}

// Fetch re-checks the signed index: a release it no longer names exactly (digest or version
// changed since resolve) is refused with no reader, never the published bytes.
func TestCovRootUpBFetchRefusesReleaseTheIndexNoLongerNames(t *testing.T) {
	body := []byte("covRootUpB published binary")
	source := covRootUpBSource(t, body, nil)
	release := covRootUpBRelease(t, source)
	for name, mutate := range map[string]func(*Release){
		"sha256":  func(r *Release) { r.SHA256 = strings.Repeat("0", 64) },
		"version": func(r *Release) { r.Version = "2026.12.11.8" },
		"length":  func(r *Release) { r.Length++ },
	} {
		t.Run(name, func(t *testing.T) {
			mutated := release
			mutate(&mutated)
			if mutated == release {
				t.Fatal("mutation did not change the release")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			reader, err := source.Fetch(ctx, mutated)
			if reader != nil {
				_ = reader.Close()
				t.Fatalf("fetch of a mutated release returned a reader: err=%v", err)
			}
			if !errors.Is(err, ErrInvalidRelease) {
				t.Fatalf("fetch of a mutated release err=%v, want %v", err, ErrInvalidRelease)
			}
		})
	}
}

// Even a release identical to the one resolve returned is refused at fetch time when the
// re-fetched signed index revokes it.
func TestCovRootUpBFetchRefusesRevokedRelease(t *testing.T) {
	body := []byte("covRootUpB published binary")
	valid := covRootUpBSource(t, body, nil)
	release := covRootUpBRelease(t, valid)
	for name, edit := range map[string]func(*releaseindex.Index){
		"revoked flag":          func(index *releaseindex.Index) { index.Revoked = true },
		"revoked versions list": func(index *releaseindex.Index) { index.RevokedVersions = []string{index.Version} },
	} {
		t.Run(name, func(t *testing.T) {
			source := covRootUpBSource(t, body, edit)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			reader, err := source.Fetch(ctx, release)
			if reader != nil {
				_ = reader.Close()
				t.Fatalf("fetch of a revoked release returned a reader: err=%v", err)
			}
			if !errors.Is(err, ErrInvalidRelease) {
				t.Fatalf("fetch of a revoked release err=%v, want %v", err, ErrInvalidRelease)
			}
		})
	}
}
