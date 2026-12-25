package filetransfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/folderunpack"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

// A folder arrives as one transfer holding a tar stream (see internal/filetransfer/folder.go). The receiver stores it as
// a folder of the transfer's name in the Inbox, by the rules of internal/folderunpack. It is checked whole when the
// upload completes and unpacked into a hidden folder that is renamed into place, so the Inbox never shows half a folder.
// A folder for another device (a phone) is held in the spool as its tar, checked the same way, and unpacked there.

func (s *Service) directoryMarker(id string) string { return filepath.Join(s.config.Root, id+".dir") }

func (s *Service) isDirectory(id string) bool {
	info, err := os.Lstat(s.directoryMarker(id))
	return err == nil && info.Mode().IsRegular()
}

// folderFailure is a folder this receiver refuses as the permanent invalid_path; other errors pass through.
func folderFailure(err error) error {
	var refused *folderunpack.Refusal
	if errors.As(err, &refused) {
		return &Error{Code: InvalidPath, Cause: refused}
	}
	return err
}

// checkFolder refuses a folder the destination cannot store, before it is published or held. Only a phone collects a
// folder held for another device, and its file system takes the names Linux takes.
func (s *Service) checkFolder(ctx context.Context, content string, transfer store.FileTransfer) error {
	platform := s.config.Platform
	if transfer.DestinationMachineID != s.config.LocalMachineID {
		platform = "linux"
	}
	file, err := os.Open(content)
	if err != nil {
		return storageFailure(err)
	}
	defer file.Close()
	return folderFailure(folderunpack.Check(&contextReader{ctx: ctx, reader: file, canceled: s.cancelSignal(transfer.ID)}, platform))
}

// unpackFolder writes the folder tar into the new folder dest. The caller removes dest on failure.
func (s *Service) unpackFolder(content, dest string) error {
	file, err := os.Open(content)
	if err != nil {
		return err
	}
	defer file.Close()
	return folderFailure(folderunpack.Unpack(file, s.config.Platform, dest))
}

// unpackToInbox publishes a folder transfer: unpack beside the final name, then rename into place without replacing
// anything (ErrExist means a name taken, as for a file). The spool keeps the tar until the folder is in place, so a failed
// attempt (full disk) removes its partial folder and a repeated complete starts again.
func (s *Service) unpackToInbox(content, root, path, id string) error {
	temporary := unpackingPath(root, id)
	if err := os.RemoveAll(temporary); err != nil {
		return err
	}
	if err := s.unpackFolder(content, temporary); err != nil {
		return errors.Join(err, os.RemoveAll(temporary))
	}
	if err := folderunpack.RenameNoReplace(temporary, path); err != nil {
		return errors.Join(err, os.RemoveAll(temporary))
	}
	return removeIfExists(content)
}

func unpackingPath(root, id string) string { return filepath.Join(root, "."+id+".publish") }

// unfinishedAge is how long an unpacking folder is left alone: right after an update the replaced process may still write it.
const unfinishedAge = 10 * time.Minute

// removeUnfinished removes the folders a process killed while unpacking left in the Inbox. The spool says where they are,
// so the Inbox itself is not read. The tar stays: a repeated complete unpacks it again.
func (s *Service) removeUnfinished(ctx context.Context) error {
	spool, err := os.ReadDir(s.config.Root)
	if err != nil {
		return err
	}
	var result error
	for _, entry := range spool {
		id, folder := strings.CutSuffix(entry.Name(), ".dir")
		if !folder || !s.publishedMarked(id) {
			continue // never began to unpack
		}
		transfer, err := s.config.Store.FileTransfer(ctx, id)
		if errors.Is(err, store.ErrNotFound) || err == nil && transfer.ReceiptPath == "" {
			continue
		}
		if err != nil {
			return errors.Join(result, err)
		}
		result = errors.Join(result, s.removeUnpacking(transfer))
	}
	return result
}

func (s *Service) removeUnpacking(transfer store.FileTransfer) error {
	lock := s.lock("batch:" + transfer.BatchID)
	if !lock.TryLock() {
		return nil // being unpacked now
	}
	defer lock.Unlock()
	path := unpackingPath(filepath.Dir(transfer.ReceiptPath), transfer.ID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && time.Since(info.ModTime()) < unfinishedAge {
		return nil
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
}
