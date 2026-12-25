package inbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/folderunpack"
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
	if !storableName(name) || size < 0 {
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
// mid-delivery leaves them, while a live writer keeps its file's time fresh. It deletes the folders a killed unpacking
// left too, those of `pb send` to this computer by their age. No other file is touched.
func RemoveStaleStaging(root string, olderThan time.Duration) error {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	var unfinished []string
	for _, entry := range entries {
		if entry.IsDir() && unpackFolderName(entry.Name()) {
			unfinished = append(unfinished, entry.Name())
			continue
		}
		if entry.IsDir() && fullMatch(entry.Name(), SelfFolderPrefix, "0123456789abcdef", 16) {
			if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) >= olderThan {
				errs = append(errs, os.RemoveAll(filepath.Join(root, entry.Name())))
			}
			continue
		}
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
	if len(unfinished) > 0 {
		errs = append(errs, removeUnfinished(root, unfinished))
	}
	return errors.Join(errs...)
}

// removeUnfinished removes unpacking folders. A delivery holds the journal lock while it unpacks, so with the lock held
// none of them is being written; a busy lock leaves them for later.
func removeUnfinished(root string, names []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	unlock, err := filelock.Lock(ctx, filepath.Join(root, journalLockName))
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		errs = append(errs, os.RemoveAll(filepath.Join(root, name)))
	}
	return errors.Join(append(errs, unlock())...)
}

// storableName reports that name is one entry of a folder, a hidden one like any other.
func storableName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= transfername.MaxBytes && utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

// Publish puts the complete file staged (in root) into root under name, or "name (2)", "name (3)" ... when taken,
// never replacing a file, and returns the path it got. A name of the Inbox's own (OwnedFileName) counts as taken. The
// caller removes staged afterwards.
func Publish(root, staged, name string) (string, error) {
	if !storableName(name) {
		return "", fmt.Errorf("%q cannot be delivered to the Inbox", name)
	}
	for index := 1; index <= maxDeliveredNames; index++ {
		numbered := transfername.Numbered(name, index)
		if OwnedFileName(numbered) {
			continue
		}
		candidate := filepath.Join(root, numbered)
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

// receiptName is the name in the Inbox folder a receipt's path holds.
func receiptName(prior receipt) (string, error) {
	name := strings.TrimPrefix(filepath.ToSlash(prior.Path), "Paperboat Inbox/")
	if name == prior.Path || filepath.Base(name) != name || name == "." || name == ".." {
		return "", storageError(errors.New("receipt journal is corrupt"))
	}
	return name, nil
}

// deliveredBefore reports that a repeated delivery's item is in the Inbox already. A file is checked against the digest.
// A folder is renamed into place whole and only then is its tar removed, so a folder with no tar left is the finished
// one; with the tar still there, publishFolder compares the two.
func deliveredBefore(root, temp string, manifest filetransfer.Manifest, prior receipt) (bool, error) {
	if prior.Digest != manifest.SHA256 {
		return false, errDigestMismatch
	}
	name, err := receiptName(prior)
	if err != nil {
		return false, err
	}
	finalPath := filepath.Join(root, name)
	info, err := os.Lstat(finalPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, storageError(err)
	}
	if manifest.Directory {
		if !info.IsDir() {
			return false, nil
		}
		if _, err := os.Lstat(temp); errors.Is(err, os.ErrNotExist) {
			return true, nil
		} else if err != nil {
			return false, storageError(err)
		}
		return false, nil
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	if info.Size() != manifest.Size {
		return false, errDigestMismatch
	}
	matches, err := fileDigestMatches(finalPath, manifest.SHA256)
	if err != nil {
		return false, storageError(err)
	}
	if !matches {
		return false, errDigestMismatch
	}
	return true, nil
}

// recordReceipt writes the receipt, before anything is published under name, and returns the path it names.
func recordReceipt(root string, receipts journal, manifest filetransfer.Manifest, name string) (string, error) {
	path := filepath.ToSlash(filepath.Join("Paperboat Inbox", name))
	receipts.Entries[manifest.TransferID] = receipt{Digest: manifest.SHA256, Path: path, At: time.Now().UTC()}
	boundJournal(&receipts)
	return path, saveJournal(root, receipts)
}

// publishFile gives the complete download temp its name in the Inbox: the one of its receipt, else a free one.
func publishFile(root, temp string, manifest filetransfer.Manifest, receipts journal) (string, error) {
	var name, path string
	var err error
	if prior, ok := receipts.Entries[manifest.TransferID]; ok {
		if name, err = receiptName(prior); err != nil {
			return "", err
		}
		path = prior.Path
	} else {
		if name, err = availableName(root, localBasename(manifest.Basename, runtime.GOOS)); err != nil {
			return "", storageError(err)
		}
		if path, err = recordReceipt(root, receipts, manifest, name); err != nil {
			return "", storageError(err)
		}
	}
	if err := publishExclusive(temp, filepath.Join(root, name)); err != nil {
		return "", storageError(err)
	}
	if err := removePublished(root, temp); err != nil {
		return "", storageError(err)
	}
	return path, nil
}

// removePublished removes the download once what was made of it is durably in the Inbox.
func removePublished(root, temp string) error {
	if err := syncDir(root); err != nil {
		return err
	}
	if err := os.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(root)
}

// publishFolder makes the folder of the downloaded tar appear in the Inbox, complete or not at all. A folder that cannot
// be stored (refused, disk full) leaves nothing behind; a stopped delivery keeps the tar for the next one.
func publishFolder(ctx context.Context, root, temp string, manifest filetransfer.Manifest, receipts journal) (string, error) {
	path, err := placeFolder(ctx, root, temp, manifest, receipts)
	if err == nil {
		if err := removePublished(root, temp); err != nil {
			return "", storageError(err)
		}
		return path, nil
	}
	if ctx.Err() != nil {
		return "", &interruptedDownload{cause: err}
	}
	// The receipt goes with the tar: deliveredBefore takes a folder without a tar for the delivered one.
	var cleanupErr error
	if _, ok := receipts.Entries[manifest.TransferID]; ok {
		delete(receipts.Entries, manifest.TransferID)
		cleanupErr = saveJournal(root, receipts)
	}
	if cleanupErr == nil {
		if removeErr := os.Remove(temp); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			cleanupErr = removeErr
		}
	}
	var refused *folderunpack.Refusal
	if cleanupErr == nil && errors.As(err, &refused) {
		return "", &inboxFailure{message: "the folder cannot be stored", stage: "delivery", code: "file_transfer_failed", cause: fmt.Errorf("%w: %v", errInvalidPath, refused)}
	}
	return "", storageError(errors.Join(err, cleanupErr))
}

// placeFolder unpacks the tar into a hidden folder beside the final name and renames that into place without replacing
// anything. The receipt is written before the rename, as for a file.
func placeFolder(ctx context.Context, root, temp string, manifest filetransfer.Manifest, receipts journal) (string, error) {
	name := ""
	if prior, ok := receipts.Entries[manifest.TransferID]; ok {
		kept, err := receiptName(prior)
		if err != nil {
			return "", err
		}
		// A crash between the rename and the tar's removal left both.
		finished := false
		err = readTar(ctx, temp, func(content io.Reader) (err error) {
			finished, err = folderunpack.Holds(content, runtime.GOOS, filepath.Join(root, kept))
			return err
		})
		if err != nil || finished {
			return prior.Path, err
		}
		name = kept
	}
	staging := filepath.Join(root, unpackPrefix+manifest.TransferID)
	if err := os.RemoveAll(staging); err != nil { // an unfinished unpacking starts again
		return "", err
	}
	err := readTar(ctx, temp, func(content io.Reader) error { return folderunpack.Unpack(content, runtime.GOOS, staging) })
	if err == nil && name != "" {
		if _, statErr := os.Lstat(filepath.Join(root, name)); !errors.Is(statErr, os.ErrNotExist) {
			name = "" // something else took the receipt's name meanwhile
		}
	}
	if err == nil && name == "" {
		name, err = availableName(root, localBasename(manifest.Basename, runtime.GOOS))
	}
	path := ""
	if err == nil {
		path, err = recordReceipt(root, receipts, manifest, name)
	}
	if err == nil {
		err = folderunpack.RenameNoReplace(staging, filepath.Join(root, name))
	}
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(staging))
	}
	return path, nil
}

// readTar reads the downloaded tar until ctx ends: unpacking a large folder takes longer than a sign-out waits.
func readTar(ctx context.Context, path string, read func(io.Reader) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return read(&contextReader{ctx: ctx, reader: file})
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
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
