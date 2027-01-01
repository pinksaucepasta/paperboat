//go:build windows

package windowsopenssh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
)

func nonexistentServiceName(t *testing.T) string {
	t.Helper()
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("PbCovR3Win19%s", hex.EncodeToString(nonce[:]))
}

func TestCollectLoopbackHealthCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	health, err := collectLoopbackHealth(ctx, Config{ServiceName: nonexistentServiceName(t)}, Result{Port: 0})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: err = %v, want context.Canceled", err)
	}
	if health.Service.Name != "" || health.Service.Exists || health.Service.State != "" || health.Service.ProcessID != 0 || health.Listeners != nil {
		t.Fatalf("cancelled ctx: health = %+v, want zero ServiceHealth", health)
	}
}

func TestCollectLoopbackHealthMissingService(t *testing.T) {
	name := nonexistentServiceName(t)
	// Port 0 would fail in collectNativeLoopbackListeners if the missing-service
	// early return at health_windows.go:24-26 were bypassed.
	health, err := collectLoopbackHealth(context.Background(), Config{ServiceName: name}, Result{Port: 0})
	if err != nil {
		t.Fatalf("missing service: err = %v, want nil", err)
	}
	if health.Service.Name != name || health.Service.Exists || health.Service.State != "" || health.Service.ProcessID != 0 || health.Service.PathName != "" || len(health.Listeners) != 0 {
		t.Fatalf("missing service: health = %+v, want only Service{Name:%q}", health, name)
	}
}

func TestQueryLoopbackServiceMissingAndInvalidName(t *testing.T) {
	name := nonexistentServiceName(t)
	record, err := queryLoopbackService(name)
	if err != nil {
		t.Fatalf("missing service: err = %v, want nil", err)
	}
	if record.Name != name || record.Exists || record.State != "" || record.ProcessID != 0 {
		t.Fatalf("missing service: record = %+v, want Name=%q and Exists=false", record, name)
	}

	badName := "PbCovR3Win19\x00Bad"
	record, err = queryLoopbackService(badName)
	if err == nil {
		t.Fatal("NUL-containing name: err = nil, want non-nil")
	}
	if record.Name != badName || record.Exists {
		t.Fatalf("NUL-containing name: record = %+v, want Name preserved and Exists=false", record)
	}
}
