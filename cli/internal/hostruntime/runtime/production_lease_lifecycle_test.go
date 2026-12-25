package runtime

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
)

type failingLeasePrivateAccess struct {
	starts int
	err    error
}

func (s *failingLeasePrivateAccess) Start(context.Context) error {
	s.starts++
	return s.err
}

func TestStartLeasePrivateAccessPreservesUserPACFailure(t *testing.T) {
	want := errors.New("interactive user registry unavailable")
	service := &failingLeasePrivateAccess{err: want}
	if err := startLeasePrivateAccess(context.Background(), service); !errors.Is(err, want) {
		t.Fatalf("isolated optional PAC start: %v", err)
	}
	if service.starts != 1 {
		t.Fatalf("starts=%d, want 1", service.starts)
	}
}

func TestStartLeasePrivateAccessPreservesRequiredFailure(t *testing.T) {
	want := errors.New("PAC start failed")
	service := &failingLeasePrivateAccess{err: want}
	if err := startLeasePrivateAccess(context.Background(), service); !errors.Is(err, want) {
		t.Fatalf("start error=%v, want %v", err, want)
	}
}

func TestStartLeasePrivateAccessAllowsHeadlessHost(t *testing.T) {
	service := &failingLeasePrivateAccess{err: fmt.Errorf("desktop session unavailable: %w", privateproxyconfig.ErrUnsupported)}
	if err := startLeasePrivateAccess(context.Background(), service); err != nil {
		t.Fatalf("headless public temporary tunnel start: %v", err)
	}
	if service.starts != 1 {
		t.Fatalf("starts=%d, want 1", service.starts)
	}
}

func TestStartLeasePrivateAccessDoesNotHideMixedUnsupported(t *testing.T) {
	service := &failingLeasePrivateAccess{err: errors.Join(privateproxyconfig.ErrUnsupported, syscall.EIO)}
	if err := startLeasePrivateAccess(t.Context(), service); !errors.Is(err, syscall.EIO) {
		t.Fatal("independent proxy failure suppressed")
	}
}
