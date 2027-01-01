package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
)

// A repository too large to read is refused with what to do.
func TestConfigRepositoryReadLimitNamesTheLimit(t *testing.T) {
	err := configRepositoryReadFailure(fmt.Errorf("read: %w", configsync.ErrRepositoryReadLimit), "main")
	if !strings.Contains(userFacingError(err), "larger than config sync reads") {
		t.Fatalf("message = %q", userFacingError(err))
	}
}
