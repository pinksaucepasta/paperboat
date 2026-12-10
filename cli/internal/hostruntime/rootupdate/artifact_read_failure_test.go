package rootupdate

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// failingArtifact is a release download whose read fails part-way; it counts its closes.
type failingArtifact struct {
	readErr error
	closes  int
}

func (a *failingArtifact) Read([]byte) (int, error) { return 0, a.readErr }
func (a *failingArtifact) Close() error             { a.closes++; return nil }

type failingArtifactSource struct {
	*fakeSource
	artifact *failingArtifact
}

func (s failingArtifactSource) Fetch(context.Context, Release) (io.ReadCloser, error) {
	return s.artifact, nil
}

// Restored for rootupdate from main 15fc66e584 (cli/internal/hostruntime/supervisorupdate/manager_test.go,
// TestCheckPreservesArtifactReadAndCloseFailures; that package is gone, rootupdate.stage replaced it): a download
// that cannot be read keeps its cause, installs nothing, is a local fault and not an invalid release (so the version
// is not blacklisted), closes the stream exactly once and leaves no staged file. Guards: rootupdate.go stage(),
// `fmt.Errorf("staging the download in %s: %w", dir, err)` (returning ErrInvalidRelease or %v fails this test) and
// `defer stream.Close()` (the close count). The close-failure half is not restored: stage ignores a Close error
// after the length, digest, format and signature of the bytes it read are verified.
func TestStagingKeepsTheArtifactReadFailureAndClosesOnce(t *testing.T) {
	h := setup(t, oldVersion)
	readFailure := errors.New("disk read failed")
	artifact := &failingArtifact{readErr: readFailure}
	h.deps.NewSource = func(string) (Source, error) {
		return failingArtifactSource{fakeSource: h.source, artifact: artifact}, nil
	}
	_, err := New(h.deps).Now(context.Background())
	if !errors.Is(err, readFailure) || errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("err = %v, want the read failure kept and not an invalid release", err)
	}
	if artifact.closes != 1 {
		t.Fatalf("artifact closed %d times, want 1", artifact.closes)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary = %q, the failed download replaced it", got)
	}
	entries, readErr := os.ReadDir(filepath.Dir(h.binary))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(h.binary) {
			t.Fatalf("a staged file %q was left behind", entry.Name())
		}
	}
}
