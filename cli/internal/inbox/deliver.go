package inbox

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// maxDeliveredNames bounds the " (n)" suffixes tried when a name is taken.
const maxDeliveredNames = 10000

// ErrDeliveredDigest means the copied bytes are not the bytes the caller measured.
var ErrDeliveredDigest = errors.New("delivered file does not match its digest")

// Deliver copies one file into the Inbox folder the way a received file arrives: it appears
// complete or not at all (written under a hidden name, checked against its digest, then linked in),
// is readable only by the owner, and never replaces a file already there (a taken name gets " (2)",
// " (3)" ... before the extension). It returns the path the file was given.
func Deliver(root, name string, size int64, digest [sha256.Size]byte, content io.Reader) (path string, err error) {
	root = linkTarget(root)
	if err := ValidatePath(root); err != nil {
		return "", err
	}
	if !deliveredName(name) || size < 0 {
		return "", fmt.Errorf("%q cannot be delivered to the Inbox", name)
	}
	file, err := StageFile(root)
	if err != nil {
		return "", err
	}
	staging := file.Name()
	defer func() {
		if removeErr := os.Remove(staging); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(file, hash), content)
	syncErr := file.Sync()
	if closeErr := errors.Join(syncErr, file.Close()); copyErr != nil || closeErr != nil {
		return "", errors.Join(copyErr, closeErr)
	}
	if written != size || !hmacEqual(hash.Sum(nil), digest[:]) {
		return "", ErrDeliveredDigest
	}
	return Publish(root, staging, name)
}

// StageFile creates an empty staging file in root for a delivery: hidden, owner-only, and named as OwnedFileName
// knows it (deliveryPrefix + 16 hex), so pb uninstall and RemoveStaleStaging recognise it.
func StageFile(root string) (*os.File, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(root, deliveryPrefix+hex.EncodeToString(random[:])), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

// RemoveStaleStaging deletes the staging files in root that nothing has written for olderThan: a process killed
// mid-delivery leaves them, while a live writer keeps its file's time fresh. No other file is touched.
func RemoveStaleStaging(root string, olderThan time.Duration) error {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !fullMatch(entry.Name(), deliveryPrefix, "0123456789abcdef", 16) {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < olderThan {
			continue
		}
		if err := os.Remove(filepath.Join(root, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Publish puts the complete file staged (in root) into root under name, or "name (2)", "name (3)" ... when taken,
// never replacing a file, and returns the path it got. The caller removes staged afterwards.
func Publish(root, staged, name string) (string, error) {
	if !deliveredName(name) {
		return "", fmt.Errorf("%q cannot be delivered to the Inbox", name)
	}
	for index := 1; index <= maxDeliveredNames; index++ {
		candidate := filepath.Join(root, transfername.Numbered(name, index))
		linkErr := publishExclusive(staged, candidate)
		if linkErr == nil {
			return candidate, nil
		}
		if !errors.Is(linkErr, os.ErrExist) {
			return "", linkErr
		}
	}
	return "", fmt.Errorf("the Inbox already holds %d files named like %q", maxDeliveredNames, name)
}

func hmacEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var difference byte
	for i := range a {
		difference |= a[i] ^ b[i]
	}
	return difference == 0
}

// publishExclusive puts staged at name without replacing anything there. A hard link does that atomically; a
// volume without hard links (FAT, exFAT) claims the name with an exclusive create and renames over the claim.
func publishExclusive(staged, name string) error {
	err := os.Link(staged, name)
	if err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	claim, claimErr := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if claimErr != nil {
		return claimErr
	}
	if closeErr := claim.Close(); closeErr != nil {
		_ = os.Remove(name)
		return closeErr
	}
	//paperboat:allow-source-policy atomic-replacement owner=inbox reason=no-hard-link-volume-claimed-name
	if renameErr := os.Rename(staged, name); renameErr != nil {
		_ = os.Remove(name)
		return renameErr
	}
	return nil
}

// linkTarget is where a linked Inbox folder (the folder itself a symlink or junction) really is; any other path,
// links in its parents included, is returned unchanged.
func linkTarget(path string) string {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 && info.Mode()&os.ModeIrregular == 0 {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}
