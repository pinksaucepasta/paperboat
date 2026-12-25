package filetransfer

import (
	"context"
	"errors"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

func (s *Service) Get(ctx context.Context, id string) (store.FileTransfer, error) {
	return s.config.Store.FileTransfer(ctx, id)
}

func (s *Service) Batch(ctx context.Context, batchID string) ([]store.FileTransfer, error) {
	return s.config.Store.FileTransfersByBatch(ctx, batchID)
}

func (s *Service) List(ctx context.Context, sourceMachineID, userID, sessionID string, limit, offset int, q, state string) (store.FileTransferPage, error) {
	return s.config.Store.FileTransfersForSource(ctx, sourceMachineID, userID, sessionID, limit, offset, q, state)
}

func (s *Service) Pending(ctx context.Context, clientID, sessionID string, limit int) ([]Waiting, error) {
	transfers, err := s.config.Store.PendingFileTransfers(ctx, clientID, sessionID, s.config.Now(), limit)
	if err != nil {
		return nil, err
	}
	waiting := make([]Waiting, len(transfers))
	for i, transfer := range transfers {
		waiting[i] = Waiting{FileTransfer: transfer, Directory: s.isDirectory(transfer.ID)}
	}
	return waiting, nil
}

func (s *Service) Receipt(ctx context.Context, id, clientID, resultCode, receiptPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.config.Store.ReceiptFileTransfer(ctx, id, clientID, resultCode, receiptPath); err != nil {
		return err
	}
	for _, path := range []string{s.contentPath(id), s.markerPath(id), s.directoryMarker(id)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &Error{Code: StorageUnavailable, Cause: err}
		}
	}
	s.cancels.Delete(id)
	return syncDir(s.config.Root)
}

func (s *Service) ReceiptBatch(ctx context.Context, receipts []store.FileTransferReceipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.config.Store.ReceiptFileTransferBatch(ctx, receipts); err != nil {
		return err
	}
	for _, receipt := range receipts {
		for _, path := range []string{s.contentPath(receipt.ID), s.markerPath(receipt.ID), s.directoryMarker(receipt.ID)} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return &Error{Code: StorageUnavailable, Cause: err}
			}
		}
		s.cancels.Delete(receipt.ID)
	}
	return syncDir(s.config.Root)
}

func (s *Service) OpenContent(ctx context.Context, id string) (*os.File, store.FileTransfer, error) {
	transfer, err := s.config.Store.FileTransfer(ctx, id)
	if err != nil {
		return nil, transfer, lookupFailure(err)
	}
	// A published transfer is in the Inbox: its spool content moved there, nothing is left to serve.
	if transfer.State != "pending" && transfer.State != "delivered" {
		return nil, transfer, &Error{Code: InvalidPath}
	}
	file, err := os.Open(s.contentPath(id))
	if err != nil {
		return nil, transfer, &Error{Code: StorageUnavailable, Cause: err}
	}
	return file, transfer, nil
}

func (s *Service) Cancel(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.cancel(ctx, id)
}
