//go:build notices

// Package notices holds the licence texts of the third-party code linked into a release build.
package notices

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
)

//go:embed notices.txt.gz
var bundled []byte

// Text is what `pb version --licenses` and `pbh version --licenses` print.
func Text() (string, error) {
	r, err := gzip.NewReader(bytes.NewReader(bundled))
	if err != nil {
		return "", err
	}
	text, err := io.ReadAll(r)
	return string(text), err
}
