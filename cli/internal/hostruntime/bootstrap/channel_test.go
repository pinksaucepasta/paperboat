package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// The release a machine follows is chosen by its own route, never by the server that answers: only route next
// takes the next channel, and only while next is newer than stable; it then also downloads the next build. A
// signed next target that does not verify fails closed instead of falling back.
func TestReleaseChannelFollowsTheRoute(t *testing.T) {
	stable, next := []byte("stable pb"), []byte("next pb")
	for name, test := range map[string]struct {
		releases []testChannelRelease
		route    string
		want     string
	}{
		"no route":         {[]testChannelRelease{{"stable", "2026.12.01.1", stable, ""}, {"next", "2026.12.02.1", next, ""}}, "", "2026.12.01.1"},
		"another route":    {[]testChannelRelease{{"stable", "2026.12.01.1", stable, ""}, {"next", "2026.12.02.1", next, ""}}, "canary", "2026.12.01.1"},
		"route next":       {[]testChannelRelease{{"stable", "2026.12.01.1", stable, ""}, {"next", "2026.12.02.1", next, ""}}, "next", "2026.12.02.1"},
		"next not signed":  {[]testChannelRelease{{"stable", "2026.12.01.1", stable, ""}}, "next", "2026.12.01.1"},
		"stable caught up": {[]testChannelRelease{{"stable", "2026.12.03.1", stable, ""}, {"next", "2026.12.02.1", next, ""}}, "next", "2026.12.03.1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(httptransport.RouteEnv, test.route)
			repository := newTestTUFRepositoryChannels(t, test.releases, time.Now().UTC().Add(time.Hour), runtime.GOOS, runtime.GOARCH, nil, 1)
			server := repository.server(t)
			defer server.Close()
			ctx, now := context.Background(), time.Now().UTC()
			client, err := newArtifactVerifier(ctx, server.URL, filepath.Join(t.TempDir(), "tuf"), repository.root, server.Client(), nil)
			if err == nil {
				err = client.Refresh()
			}
			if err != nil {
				t.Fatal(err)
			}
			index, err := verifiedIndex(client, now, runtime.GOOS, runtime.GOARCH)
			if err != nil || index.Version != test.want {
				t.Fatalf("release = %q, %v; want %q", index.Version, err, test.want)
			}
			path, err := fetchVerifiedReleaseComponentWithRoot(ctx, server.URL, filepath.Join(t.TempDir(), "targets"), index, "pb", server.Client(), now, repository.root, runtime.GOOS, runtime.GOARCH)
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(path)
			if err != nil || (string(body) == string(next)) != (test.want == "2026.12.02.1") {
				t.Fatalf("downloaded %q, %v for %s", body, err, test.want)
			}
		})
	}
}

func TestInvalidNextTargetFailsClosed(t *testing.T) {
	t.Setenv(httptransport.RouteEnv, "next")
	repository := newTestTUFRepositoryChannels(t, []testChannelRelease{{"stable", "2026.12.01.1", []byte("stable pb"), ""}, {"next", "2026.12.02.1", []byte("next pb"), "stable"}}, time.Now().UTC().Add(time.Hour), runtime.GOOS, runtime.GOARCH, nil, 1)
	server := repository.server(t)
	defer server.Close()
	client, err := newArtifactVerifier(context.Background(), server.URL, filepath.Join(t.TempDir(), "tuf"), repository.root, server.Client(), nil)
	if err == nil {
		err = client.Refresh()
	}
	if err != nil {
		t.Fatal(err)
	}
	// The next target's signed index names the stable channel: refused, not replaced by stable.
	if _, err := verifiedIndex(client, time.Now().UTC(), runtime.GOOS, runtime.GOARCH); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("an invalid next target was accepted or skipped: %v", err)
	}
	t.Setenv(httptransport.RouteEnv, "")
	if index, err := verifiedIndex(client, time.Now().UTC(), runtime.GOOS, runtime.GOARCH); err != nil || index.Version != "2026.12.01.1" {
		t.Fatalf("a stable machine was affected by the next target: %q, %v", index.Version, err)
	}
}
