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

// A download that cannot be read keeps its cause, installs nothing, is a local fault and not an
// invalid release (so the version is not blacklisted), closes the stream once and leaves no staged
// file.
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

// An artifact read or close failure keeps both causes reachable with errors.Is, is not
// ErrInvalidRelease, installs nothing, closes the stream once and never exposes the underlying private
// error text.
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
