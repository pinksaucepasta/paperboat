package serve

import (
	"errors"
	"os"
	"path/filepath"
)

type SourceKind string

const (
	SourceFile      SourceKind = "file"
	SourceDirectory SourceKind = "directory"
)

var (
	ErrInvalidSource = errors.New("invalid serve source")
	ErrSourceChanged = errors.New("serve source changed")
)

type serveOperationError struct {
	message string
	cause   error
}

func (e serveOperationError) Error() string { return e.message }
func (e serveOperationError) Unwrap() error { return e.cause }

func serveOperationFailure(message string, causes ...error) error {
	cause := errors.Join(causes...)
	if cause == nil {
		return nil
	}
	return serveOperationError{message: message, cause: cause}
}

// Source is a canonical, identity-pinned local file or directory.
type Source struct {
	Path string
	Kind SourceKind
	info os.FileInfo
}

func (s Source) Identity() (string, error) {
	if err := s.Revalidate(); err != nil {
		return "", err
	}
	return sourceIdentity(s.info), nil
}

func (s Source) Revalidate() error {
	if !filepath.IsAbs(s.Path) || s.info == nil || s.Kind != SourceFile && s.Kind != SourceDirectory {
		return ErrInvalidSource
	}
	info, err := os.Stat(s.Path)
	if err != nil {
		return serveOperationFailure("selected serve source changed or became unavailable", ErrSourceChanged, err)
	}
	if !os.SameFile(s.info, info) || s.Kind == SourceFile && !info.Mode().IsRegular() || s.Kind == SourceDirectory && !info.IsDir() {
		return ErrSourceChanged
	}
	return nil
}
