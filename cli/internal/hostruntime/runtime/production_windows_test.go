//go:build windows

package runtime

import (
	"context"
	"errors"
	"testing"
)

func TestWindowsProductionHostRejectsIncompleteConfiguration(t *testing.T) {
	_, err := NewProductionHost(context.Background(), "test", func(string) string { return "" })
	if !errors.Is(err, ErrProductionInvalid) {
		t.Fatalf("error = %v, want production configuration rejection", err)
	}
}
