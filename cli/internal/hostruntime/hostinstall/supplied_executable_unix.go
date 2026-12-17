//go:build linux || darwin

package hostinstall

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/binarytarget"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// CheckSuppliedExecutable runs the root step's file checks as the invoking user (uid), before any administrator
// prompt, so a refusal names its fix.
func CheckSuppliedExecutable(path string, uid int) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrInvalidRequest
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspecting %s: %w", path, err)
	}
	return suppliedExecutableProblem(path, info, uid)
}

// suppliedExecutableProblem: a regular file, writable by nobody but its owner, owned by root or the login user (who
// can already act as root, so trusting their file adds no authority).
func suppliedExecutableProblem(path string, info os.FileInfo, uid int) error {
	switch {
	case !info.Mode().IsRegular():
		return &SuppliedExecutableError{Path: path, Reason: "is not a regular file", Fix: "run the real pb file directly, not a link or directory"}
	case info.Mode().Perm()&0o022 != 0:
		return &SuppliedExecutableError{Path: path, Reason: fmt.Sprintf("is writable by other users (mode %04o)", info.Mode().Perm()), Fix: "run `chmod go-w " + path + "`"}
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (int(stat.Uid) != 0 && int(stat.Uid) != uid) {
		return &SuppliedExecutableError{Path: path, Reason: "is owned by another user", Fix: "copy it to a file you own (or run `sudo chown " + strconv.Itoa(uid) + " " + path + "`)"}
	}
	return nil
}

// copySuppliedExecutable is the root step's copy of the supplied pb to target: one descriptor opened without following
// a link, that descriptor checked (suppliedExecutableProblem, size), and target replaced only when the bytes copied
// are exactly the ones the caller verified (length and SHA-256), so a file changed after the check is refused. Root
// writes only these bytes. They stream through: the whole pb read into root's memory (io.ReadAll, ~2x the file while
// it grew) stayed resident through the install's readiness wait and starved 512 MiB containers (canaries 2026-12-18).
func copySuppliedExecutable(path string, loginUID int, source installsource.Source, target string) (resultErr error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrInvalidRequest
	}
	// O_NONBLOCK: opening a FIFO planted at path must not hang the root step; the descriptor check refuses it.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return &SuppliedExecutableError{Path: path, Reason: "is not a regular file", Fix: "run the real pb file directly, not a link or directory"}
	}
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspecting %s: %w", path, err)
	}
	if problem := suppliedExecutableProblem(path, info, loginUID); problem != nil {
		return problem
	}
	if info.Size() != source.Length || info.Size() < 1 || info.Size() > installsource.MaxBytes {
		return fmt.Errorf("%w: %s changed after it was checked", ErrInvalidRequest, path)
	}
	// The checked descriptor, never the path again: a FIFO swapped in there would hang the root step.
	if err := binarytarget.ValidateFile(file, runtime.GOOS, runtime.GOARCH); err != nil {
		return fmt.Errorf("%s is not a pb for this computer: %w", path, err)
	}
	verified := &verifiedReader{r: io.LimitReader(file, source.Length+1), hash: sha256.New(), source: source}
	err = atomicfile.WriteFrom(target, verified, ownedBy(0o755))
	if errors.Is(err, errSuppliedChanged) {
		return fmt.Errorf("%w: %s changed after it was checked", ErrInvalidRequest, path)
	}
	return err
}

var errSuppliedChanged = errors.New("the supplied pb is not the verified one")

// verifiedReader reads the supplied pb and, at its end, fails with errSuppliedChanged unless the bytes read were
// exactly the verified length and SHA-256, so the copy is never published.
type verifiedReader struct {
	r      io.Reader
	hash   hash.Hash
	n      int64
	source installsource.Source
}

func (v *verifiedReader) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	v.hash.Write(p[:n])
	v.n += int64(n)
	if errors.Is(err, io.EOF) && (v.n != v.source.Length || hex.EncodeToString(v.hash.Sum(nil)) != v.source.SHA256) {
		return n, errSuppliedChanged
	}
	return n, err
}
