package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// Without an owner pb's service gives every redial an empty queue, and what was typed during a gap is gone.
func TestSharedJoinOwnsItsInputAcrossRedials(t *testing.T) {
	queue := resolver.NewTerminalInputQueue(1)
	var first, redial resolver.TerminalTarget
	ownSharedInput(&first, "attachment_one", queue)
	ownSharedInput(&redial, "attachment_one", queue)
	if first.InputOwner == "" || redial.InputOwner != first.InputOwner || redial.InputAttachmentID != first.InputAttachmentID || redial.InputQueue != queue {
		t.Fatalf("first %+v, redial %+v", first, redial)
	}
}
