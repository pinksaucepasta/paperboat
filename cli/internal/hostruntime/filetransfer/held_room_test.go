package filetransfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/iotest"
	"time"
)

func heldRequest(app, delivery string, size int64, mode string) CreateRequest {
	request := requestFor([]byte("x"))
	request.BatchID, request.SessionID = "fb_"+delivery, delivery
	request.DestinationMachineID, request.DeliveryClientID = app, app
	request.Files[0].Size, request.TransferMode = size, mode
	if mode == "automatic" {
		request.MaxBytes = size
	}
	return request
}

// Files held for phones share one limit on the machine, however many phones there are.
func TestHeldFilesHaveOneLimitForTheWholeMachine(t *testing.T) {
	service, _, _ := newService(t)
	service.config.FreeSpace = func(string) (uint64, error) { return 1 << 50, nil }
	perDevice := service.Policy().MaxPendingSpoolBytes
	hold := func(app, delivery string, size int64, mode string) error {
		created, err := service.Create(context.Background(), heldRequest(app, delivery, size, mode))
		if err == nil { // all of it arrived: only two uploads run at once
			err = errors.Join(service.config.Store.CommitFileTransferOffset(context.Background(), created[0].ID, 0, size, time.Time{}),
				service.config.Store.CompleteFileTransfer(context.Background(), created[0].ID, service.config.LocalMachineID))
		}
		return err
	}
	for i := range heldBatches {
		if err := hold(fmt.Sprint("app_", i), fmt.Sprint("delivery_", i), perDevice, "automatic"); err != nil {
			t.Fatalf("phone %d: %v", i, err)
		}
	}
	var refusal *Error
	if err := hold("app_one_more", "delivery_more", 1, "automatic"); !errors.As(err, &refusal) || refusal.Code != ResourceLimit {
		t.Fatalf("a send past the machine's total = %v", err)
	}
	// The sender chose Unlimited: only the disk bounds it.
	if err := hold("app_one_more", "delivery_unlimited", perDevice, "unlimited"); err != nil {
		t.Fatalf("an unlimited send: %v", err)
	}
}

// Whatever is held, and whatever is still arriving, the disk keeps room for the machine's own work.
func TestHeldFilesLeaveTheDiskRoom(t *testing.T) {
	service, _, _ := newService(t)
	free := uint64(heldReserveBytes + 10<<20)
	service.config.FreeSpace = func(string) (uint64, error) { return free, nil }
	if _, err := service.Create(context.Background(), heldRequest("app_1", "delivery_1", 6<<20, "unlimited")); err != nil {
		t.Fatalf("a send that fits: %v", err)
	}
	var refusal *Error
	if _, err := service.Create(context.Background(), heldRequest("app_2", "delivery_2", 6<<20, "unlimited")); !errors.As(err, &refusal) || refusal.Code != InsufficientStorage || refusal.FreeBytes != 4<<20 {
		t.Fatalf("a send into the reserve = %#v", err)
	}
	if _, err := service.Create(context.Background(), heldRequest("app_2", "delivery_3", 4<<20, "automatic")); err != nil {
		t.Fatalf("a send that still fits: %v", err)
	}
}

// Files held for another device keep their place while they come in, however long that takes; an upload that stops
// is given up after the idle time.
func TestASlowUploadToHoldKeepsItsPlace(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	service, _, _ := newService(t, func(c *Config) { c.Now = func() time.Time { return now } })
	data := []byte("slow")
	request := requestFor(data)
	request.BatchID, request.SessionID, request.DestinationMachineID, request.DeliveryClientID = "held:request_1", "request_1", "request_1", "request_1"
	created, err := service.Create(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		if err := service.CleanupExpired(t.Context()); err != nil {
			t.Fatal(err)
		}
		batch, err := service.Batch(t.Context(), "held:request_1")
		if err != nil || len(batch) != 1 {
			t.Fatalf("batch = %+v, %v", batch, err)
		}
		return batch[0].State
	}
	for i := range data[:3] {
		now = now.Add(8 * time.Minute)
		// The sender is cut off after each byte; what arrived counts.
		if _, err := service.Append(t.Context(), created[0].ID, int64(i), io.MultiReader(bytes.NewReader(data[i:i+1]), iotest.ErrReader(io.ErrUnexpectedEOF))); err == nil {
			t.Fatal("a cut upload succeeded")
		}
		if got := state(); got != "uploading" {
			t.Fatalf("after %d minutes with progress the upload is %q", 8*(i+1), got)
		}
	}
	now = now.Add(11 * time.Minute)
	if got := state(); got != "failed" {
		t.Errorf("an upload nobody continues is %q, want failed", got)
	}
}
