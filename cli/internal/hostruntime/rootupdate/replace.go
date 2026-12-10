package rootupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// writeTemp copies src into a new temporary file in dir (mode 0700: only root runs it until it is verified and
// swapIn makes it 0755), fsyncs it and returns its path. The caller renames it into place or removes it.
func writeTemp(dir, prefix string, src io.Reader, limit int64) (string, int64, string, error) {
	//paperboat:allow-source-policy atomic-replacement owner=rootupdate reason=same-directory-temp-for-atomic-binary-replace
	file, err := os.CreateTemp(dir, prefix)
	if err != nil {
		return "", 0, "", err
	}
	path := file.Name()
	fail := func(err error) (string, int64, string, error) {
		file.Close()
		os.Remove(path)
		return "", 0, "", err
	}
	if err := file.Chmod(0o700); err != nil {
		return fail(err)
	}
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(src, limit+1))
	if err != nil {
		return fail(err)
	}
	if written > limit {
		return fail(errTooLarge)
	}
	if err := file.Sync(); err != nil {
		return fail(err)
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return "", 0, "", err
	}
	return path, written, hex.EncodeToString(hash.Sum(nil)), nil
}

var errTooLarge = errors.New("the file is larger than expected")

// installBinary copies the file at source beside binary, checks the copy's exact length and digest (both
// required: a rollback never installs unverified bytes), and swaps it in.
func installBinary(ctx context.Context, source, binary string, length int64, digest, replacedVersion string) error {
	if length <= 0 || digest == "" {
		return errors.New("the previous version has no recorded length and digest")
	}
	temp, _, _, err := copyVerified(source, filepath.Dir(binary), stagePattern, length, digest)
	if err != nil {
		return err
	}
	if err := swapIn(ctx, temp, binary, replacedVersion); err != nil {
		os.Remove(temp)
		return err
	}
	return nil
}

// copyVerified copies the regular file src into a temporary file in dir and checks the copy against the expected
// length and digest (empty digest: no check).
func copyVerified(src, dir, prefix string, length int64, digest string) (string, int64, string, error) {
	info, err := os.Lstat(src)
	if err != nil {
		return "", 0, "", err
	}
	if !info.Mode().IsRegular() {
		return "", 0, "", fmt.Errorf("%s is not a regular file", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return "", 0, "", err
	}
	defer in.Close()
	limit := maxBinaryBytes
	if length > 0 {
		limit = length
	}
	path, written, sum, err := writeTemp(dir, prefix, in, limit)
	if err != nil {
		return "", 0, "", err
	}
	if length > 0 && written != length || digest != "" && !strings.EqualFold(sum, digest) {
		os.Remove(path)
		return "", 0, "", ErrInvalidRelease
	}
	return path, written, sum, nil
}

// savePrevious keeps a copy of the running binary in statedir.UpdateDir() for rollback and returns its digest and
// length.
func savePrevious(binary string) (string, int64, error) {
	dir := filepath.Dir(PreviousBinary())
	if err := ensureStateDir(dir); err != nil {
		return "", 0, err
	}
	temp, length, digest, err := copyVerified(binary, dir, ".pb.previous-*", 0, "")
	if err != nil {
		return "", 0, err
	}
	if length == 0 {
		os.Remove(temp)
		return "", 0, fmt.Errorf("%s is empty", binary)
	}
	//paperboat:allow-source-policy atomic-replacement owner=rootupdate reason=publish-rollback-copy-in-root-update-dir
	if err := os.Rename(temp, PreviousBinary()); err != nil {
		os.Remove(temp)
		return "", 0, err
	}
	return digest, length, syncDir(dir)
}

func syncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	if err := handle.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) && !isSyncUnsupported(err) {
		return err
	}
	return nil
}

// binaryIntact reports whether binary names a regular, non-empty file (a swap that failed half-way on Windows can
// leave the path empty).
func binaryIntact(binary string) bool {
	info, err := os.Lstat(binary)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
