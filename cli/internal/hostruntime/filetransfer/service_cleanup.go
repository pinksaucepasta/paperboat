package filetransfer

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// CleanupExpired removes transfer records and content after their independent retention deadline, and folders a killed
// process left half unpacked.
func (s *Service) CleanupExpired(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := s.config.Now()
	transfers, err := s.config.Store.ExpiredFileTransfers(ctx, now)
	if err != nil {
		return classifyCleanupFailure(err)
	}
	result := s.removeUnfinished(ctx)
	expired := make([]store.FileTransfer, 0, len(transfers))
	// Held until the records are expired: a writer that got its file in between would renew the lease of a deleted one.
	var held []*os.File
	defer func() {
		for _, file := range held {
			_ = file.Close()
		}
	}()
	for _, transfer := range transfers {
		batchLock := s.lock("batch:" + transfer.BatchID)
		batchLock.Lock()
		s.signalCancel(transfer.ID)
		if err := s.waitForWrites(ctx, []store.FileTransfer{transfer}); err != nil {
			result = errors.Join(result, err)
			batchLock.Unlock()
			continue
		}
		transferLock := s.lock(transfer.ID)
		transferLock.Lock()
		if file, openErr := openSpoolFile(s.partialPath(transfer.ID), true); openErr == nil {
			locked, lockErr := tryLockSpoolFile(file)
			if !locked { // the worker an update replaced still writes it; its next commit renews the lease
				result = errors.Join(result, lockErr, file.Close())
				s.cancels.Delete(transfer.ID)
				transferLock.Unlock()
				batchLock.Unlock()
				continue
			}
			held = append(held, file)
		}
		current, getErr := s.config.Store.FileTransfer(ctx, transfer.ID)
		if getErr != nil {
			if errors.Is(getErr, store.ErrNotFound) {
				transferLock.Unlock()
				batchLock.Unlock()
				continue
			}
			result = errors.Join(result, getErr)
			transferLock.Unlock()
			batchLock.Unlock()
			continue
		}
		if current.ExpiresAt.After(now) || !expirationState(current.State) {
			s.cancels.Delete(current.ID)
			transferLock.Unlock()
			batchLock.Unlock()
			continue
		}
		if err := s.waitForWrites(ctx, []store.FileTransfer{current}); err != nil {
			result = errors.Join(result, err)
			transferLock.Unlock()
			batchLock.Unlock()
			continue
		}
		if removeErr := s.removeSpoolFiles(current); removeErr != nil {
			result = errors.Join(result, removeErr)
			transferLock.Unlock()
			batchLock.Unlock()
			continue
		}
		expired = append(expired, current)
		transferLock.Unlock()
		batchLock.Unlock()
	}
	if len(expired) > 0 {
		if err := syncDir(s.config.Root); err != nil {
			result = errors.Join(result, err)
		} else if err := s.config.Store.ExpireFileTransfers(ctx, expired); err != nil {
			result = errors.Join(result, err)
		} else {
			for _, transfer := range expired {
				s.cancels.Delete(transfer.ID)
			}
		}
	}
	return classifyCleanupFailure(result)
}

// HeldDeliveries names what this machine keeps for apps to collect.
func (s *Service) HeldDeliveries(ctx context.Context) ([]operationrevocation.HeldDelivery, error) {
	return s.config.Store.HeldFileTransfers(ctx)
}

// HeldFiles names the files of one delivery this machine keeps for an app.
func (s *Service) HeldFiles(ctx context.Context, d operationrevocation.HeldDelivery) ([]storedfiles.File, error) {
	return s.config.Store.HeldFiles(ctx, d)
}

// HeldArrived gets a token when a batch kept for another device is complete. For one consumer.
func (s *Service) HeldArrived() <-chan struct{} { return s.heldArrived }

// HeldSend is the one file this machine has of a held send, its sealed parts, kept under the send's request id.
// store.ErrNotFound when it has none.
func (s *Service) HeldSend(ctx context.Context, requestID string) (path string, transfer store.FileTransfer, err error) {
	transfers, err := s.Pending(ctx, requestID, requestID, 2)
	if err != nil {
		return "", store.FileTransfer{}, err
	}
	if len(transfers) != 1 {
		return "", store.FileTransfer{}, store.ErrNotFound
	}
	return s.contentPath(transfers[0].ID), transfers[0].FileTransfer, nil
}

// EndHeld deletes deliveries nobody can collect any more.
func (s *Service) EndHeld(ctx context.Context, ended []operationrevocation.HeldDelivery) error {
	if len(ended) == 0 {
		return nil
	}
	var result error
	for _, d := range ended {
		result = errors.Join(result, s.config.Store.EndHeldFileTransfers(ctx, d, s.config.Now()))
	}
	return errors.Join(result, s.CleanupExpired(ctx))
}

func expirationState(state string) bool {
	switch state {
	case "created", "uploading", "published", "pending", "failed":
		return true
	default:
		return false
	}
}

type CleanupWorker struct {
	Service  *Service
	Interval time.Duration
	cancel   context.CancelFunc
	done     chan struct{}
}

func (w *CleanupWorker) Start(parent context.Context) error {
	if w == nil || w.Service == nil || parent == nil {
		return &Error{Code: InvalidPath}
	}
	interval := w.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel, w.done = cancel, make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(w.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		failureActive := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := w.Service.CleanupExpired(ctx)
				if err == nil {
					failureActive = false
					continue
				}
				if onlyContextTermination(err) {
					continue
				}
				if !failureActive {
					errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "transfer", "lifecycle", "file_transfer_failed", err)
					failureActive = true
				}
			}
		}
	}()
	return nil
}

func (w *CleanupWorker) Shutdown(ctx context.Context) error {
	if w.cancel == nil {
		return nil
	}
	w.cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
