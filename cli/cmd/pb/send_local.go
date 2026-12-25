package main

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// deliverToThisComputer is `pb send --to <this computer>`: the files are copied into this
// computer's own Inbox folder, where a received file would be listed, with no transfer. A batch is
// delivered whole or not at all.
func deliverToThisComputer(batchID, sourceMachineID, destinationMachineID, userID string, sources []filetransfer.Source) (filetransfer.Batch, error) {
	root, err := configuredInboxPath()
	if err != nil {
		return filetransfer.Batch{}, err
	}
	now := time.Now().UTC()
	batch := filetransfer.Batch{BatchID: batchID}
	rollback := func(cause error) (filetransfer.Batch, error) {
		for _, path := range batch.Paths {
			if removeErr := os.RemoveAll(path); removeErr != nil && !os.IsNotExist(removeErr) {
				cause = fmt.Errorf("%w (and %s could not be removed: %v)", cause, path, removeErr)
			}
		}
		return filetransfer.Batch{}, cause
	}
	for _, source := range sources {
		if _, err := source.Reader.Seek(0, io.SeekStart); err != nil {
			return rollback(err)
		}
		var path string
		if source.Folder != nil {
			path, err = deliverFolderToThisComputer(root, source)
		} else {
			path, err = inbox.Deliver(root, source.Basename, source.Size, source.SHA256, source.Reader)
		}
		if err != nil {
			return rollback(fmt.Errorf("copy %s into the Inbox: %w", source.Basename, err))
		}
		batch.Paths = append(batch.Paths, path)
		fileID, err := inbox.FileID(root, filepath.Base(path))
		if err != nil {
			return rollback(fmt.Errorf("find %s in the Inbox: %w", source.Basename, err))
		}
		batch.FileIDs = append(batch.FileIDs, fileID)
		batch.Transfers = append(batch.Transfers, filetransfer.Manifest{
			TransferID: selfTransferID(fileID), BatchID: batchID, SourceMachineID: sourceMachineID, DestinationMachineID: destinationMachineID, InitiatingUserID: userID,
			Basename: source.Basename, Size: source.Size, SHA256: hex.EncodeToString(source.SHA256[:]),
			CommittedOffset: source.Size, State: "delivered", ReceiptPath: path, CreatedAt: now,
		})
	}
	return batch, nil
}

// selfTransferID names a file delivered to this computer by the file's id in its Inbox, so the id
// in a send receipt stays valid for `pb send list|status` afterwards.
func selfTransferID(fileID string) string { return protocol.SelfTransferIDPrefix + fileID }

// thisComputerTransfers answers `pb send list|status|cancel --on <this computer>`: files sent to the
// computer you are on are copied into its Inbox, so its Inbox is the history.
type thisComputerTransfers struct {
	root, machineID, userID string
}

type transferHistory interface {
	Close() error
	ListPage(ctx context.Context, sessionID string, limit, offset int, query, state string) (filetransfer.HistoryPage, error)
	Status(ctx context.Context, id string) (filetransfer.Manifest, error)
	Cancel(ctx context.Context, id string) error
}

func (t thisComputerTransfers) manifests() ([]filetransfer.Manifest, error) {
	files, _, err := inbox.Entries(t.root, inbox.ScanLimit)
	if err != nil {
		return nil, err
	}
	manifests := make([]filetransfer.Manifest, 0, len(files))
	for _, file := range files {
		if file.Folder {
			file.Size, _ = inbox.Size(t.root, file.ID) // unreadable: listed without its size
		}
		manifests = append(manifests, filetransfer.Manifest{
			TransferID: selfTransferID(file.ID), SourceMachineID: t.machineID, DestinationMachineID: t.machineID, InitiatingUserID: t.userID,
			Basename: file.Name, Size: file.Size, CommittedOffset: file.Size, State: "delivered",
			ReceiptPath: filepath.Join(t.root, file.Name), CreatedAt: file.ReceivedAt,
		})
	}
	return manifests, nil
}

func (t thisComputerTransfers) ListPage(_ context.Context, _ string, limit, offset int, query, state string) (filetransfer.HistoryPage, error) {
	all, err := t.manifests()
	if err != nil {
		return filetransfer.HistoryPage{}, err
	}
	matched := all[:0:0]
	for _, item := range all {
		if (state == "" || state == item.State) && (query == "" || strings.Contains(item.Basename, query) || strings.Contains(item.TransferID, query)) {
			matched = append(matched, item)
		}
	}
	page := filetransfer.HistoryPage{Items: []filetransfer.Manifest{}}
	page.Pagination.Limit, page.Pagination.Offset, page.Pagination.Total = limit, offset, len(matched)
	if offset < len(matched) {
		page.Items = matched[offset:min(offset+limit, len(matched))]
	}
	if next := offset + len(page.Items); len(page.Items) > 0 && next < len(matched) {
		page.Pagination.NextOffset = &next
	}
	return page, nil
}

func (t thisComputerTransfers) Status(_ context.Context, id string) (filetransfer.Manifest, error) {
	all, err := t.manifests()
	if err != nil {
		return filetransfer.Manifest{}, err
	}
	for _, item := range all {
		if item.TransferID == id {
			return item, nil
		}
	}
	return filetransfer.Manifest{}, errors.New("no file with that transfer ID is in this computer's Inbox (it may have been removed)")
}

func (thisComputerTransfers) Close() error { return nil }

func (thisComputerTransfers) Cancel(context.Context, string) error {
	return errors.New("a file sent to this computer is delivered at once; there is nothing to cancel (remove it with `pb inbox`)")
}

// noopCloser stands in for the transfer lease when there is no transfer connection to release.
type noopCloser struct{}

func (noopCloser) Close() error { return nil }

// deliverFolderToThisComputer unpacks a folder source's own tar stream into a hidden folder of the Inbox, checks its
// digest, and renames it into place under a free name ("name (2)" when taken), so the Inbox never shows half a folder.
// Like a received folder: folders 0700, files 0600, entries checked as the receiver checks them.
func deliverFolderToThisComputer(root string, source filetransfer.Source) (string, error) {
	if err := inbox.ValidatePath(root); err != nil {
		return "", err
	}
	if reason := transfername.Refusal(runtime.GOOS, source.Basename); reason != "" {
		return "", fmt.Errorf("%q cannot be delivered to the Inbox: %s", source.Basename, reason)
	}
	_ = inbox.RemoveStaleStaging(root, time.Hour) // what a killed send left; never stops this one
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	staging := filepath.Join(root, inbox.SelfFolderPrefix+hex.EncodeToString(random[:]))
	if err := os.Mkdir(staging, 0o700); err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(staging)
		}
	}()
	hash := sha256.New()
	archive := tar.NewReader(io.TeeReader(source.Reader, hash))
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		rel := strings.TrimSuffix(header.Name, "/")
		if reason := transfername.FolderPathRefusal(runtime.GOOS, rel); reason != "" {
			return "", fmt.Errorf("%s/%s: %s", source.Basename, rel, reason)
		}
		path := filepath.Join(staging, filepath.FromSlash(rel))
		if inside, err := filepath.Rel(staging, path); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) || filepath.IsAbs(inside) {
			return "", fmt.Errorf("%s/%s: outside the folder", source.Basename, rel)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o700); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return "", err
			}
			out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return "", err
			}
			_, copyErr := io.CopyN(out, archive, header.Size)
			if err := errors.Join(copyErr, out.Close()); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("%s/%s: only folders and regular files are stored", source.Basename, rel)
		}
	}
	// The tar writer pads its end; read the rest so the digest covers the whole stream.
	if _, err := io.Copy(hash, source.Reader); err != nil {
		return "", err
	}
	var digest [sha256.Size]byte
	copy(digest[:], hash.Sum(nil))
	if digest != source.SHA256 {
		return "", inbox.ErrDeliveredDigest
	}
	for index := 1; index <= 1000; index++ {
		name := transfername.Numbered(source.Basename, index)
		if inbox.OwnedFileName(name) {
			continue
		}
		candidate := filepath.Join(root, name)
		if runtime.GOOS == "windows" {
			// Windows rename never replaces an existing name, so it is the claim.
			if _, err := os.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
				continue
			}
		} else if err := os.Mkdir(candidate, 0o700); err != nil {
			// Claim the name first (exclusive); the rename then replaces only this empty folder.
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", err
		}
		//paperboat:allow-source-policy atomic-replacement owner=file-transfer reason=self-send-folder-publish-into-claimed-name
		if err := os.Rename(staging, candidate); err != nil {
			return "", err
		}
		keep = true
		return candidate, nil
	}
	return "", fmt.Errorf("the Inbox already holds 1000 items named like %q", source.Basename)
}
