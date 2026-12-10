package rootupdate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// failingArtifact is a release download whose read fails part-way; it counts its closes.
type failingArtifact struct {
	reader   io.Reader // when set, reads serve it instead of failing
	readErr  error
	closeErr error
	closes   int
}

func (a *failingArtifact) Read(p []byte) (int, error) {
	if a.reader != nil {
		return a.reader.Read(p)
	}
	return 0, a.readErr
}
func (a *failingArtifact) Close() error { a.closes++; return a.closeErr }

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
// `defer stream.Close()` (the close count). The close-failure half is covered by
// TestCheckPreservesArtifactReadAndCloseFailures below, which fails on the tip: stage ignores a Close error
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

// PRODUCT BUG (tip): restores main 15fc66e584 TestCheckPreservesArtifactReadAndCloseFailures
// (supervisorupdate/manager_test.go:155), whose behaviour is: an artifact read or close failure keeps both
// underlying causes reachable with errors.Is, is not ErrInvalidRelease (a local fault, not a bad release, so
// the version is not blacklisted), installs nothing, closes the stream exactly once, and never exposes the
// underlying private error text — writeArtifact wrapped every staging failure in artifactTransferError
// (manager.go:545), whose Error() is the generic "supervisor update artifact staging failed" and whose
// Unwrap keeps the causes. The tip's successor, rootupdate stage() (rootupdate.go:733), does neither:
// `defer stream.Close()` discards a Close error entirely (a close failure after a good read installs the
// candidate), and a read failure is returned as `fmt.Errorf("staging the download in %s: %w", dir, err)`,
// whose Error() carries the source's private text verbatim. The read-cause half above
// (TestStagingKeepsTheArtifactReadFailureAndClosesOnce) asserts only errors.Is, so the text exposure is
// unguarded there. This test FAILS on the tip by design; the fix is stage() joining the Close error and
// wrapping staging failures in a sanitized error that keeps the causes.
func TestCheckPreservesArtifactReadAndCloseFailures(t *testing.T) {
	for _, test := range []struct {
		name     string
		artifact func(data []byte) *failingArtifact
		closeErr error
		causes   []error
		private  []string
	}{
		{
			name: "read failure",
			artifact: func([]byte) *failingArtifact {
				return &failingArtifact{readErr: errors.Join(errors.New("private component read detail"), syscall.EIO)}
			},
			closeErr: errors.Join(errors.New("private component close detail"), syscall.EBADF),
			causes:   []error{syscall.EIO, syscall.EBADF},
			private:  []string{"private component read detail", "private component close detail"},
		},
		{
			name: "close failure",
			artifact: func(content []byte) *failingArtifact {
				return &failingArtifact{reader: bytes.NewReader(content)}
			},
			closeErr: errors.Join(errors.New("private component close detail"), syscall.EIO),
			causes:   []error{syscall.EIO},
			private:  []string{"private component close detail"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := setup(t, oldVersion)
			stream := test.artifact(h.source.data)
			stream.closeErr = test.closeErr
			h.deps.NewSource = func(string) (Source, error) {
				return failingArtifactSource{fakeSource: h.source, artifact: stream}, nil
			}
			_, err := New(h.deps).Now(context.Background())
			if err == nil || errors.Is(err, ErrInvalidRelease) {
				t.Fatalf("artifact failure err=%v, want a local staging failure (not nil, not an invalid release)", err)
			}
			for _, cause := range test.causes {
				if !errors.Is(err, cause) {
					t.Fatalf("artifact cause %v was lost: %v", cause, err)
				}
			}
			for _, privateText := range test.private {
				if strings.Contains(err.Error(), privateText) {
					t.Fatalf("private artifact error escaped: %q", err.Error())
				}
			}
			if stream.closes != 1 {
				t.Fatalf("artifact source close count=%d, want 1", stream.closes)
			}
			if got := h.read(h.binary); got != "old binary" {
				t.Fatalf("binary = %q, the failed download replaced it", got)
			}
		})
	}
}
