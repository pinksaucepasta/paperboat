package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

func TestCovPbMiscDescriptorFileTransferPolicy(t *testing.T) {
	// Distinct sentinels per field, including AutomaticMaxBatchBytes (9001), which has no
	// filetransfer.Policy field: copying it into any bound field would change that field's value.
	target := &resolver.FileTransferTarget{Policy: api.FileTransferPolicy{
		Revision:               "cov-revision-7",
		MaxBatchFiles:          101,
		AutomaticMaxBatchBytes: 9001,
		MaxConcurrentTransfers: 202,
		RetentionSeconds:       303,
		DeliveryTimeoutSeconds: 404,
		MaxPendingSpoolBytes:   505,
	}}
	want := filetransfer.Policy{
		Revision:               "cov-revision-7",
		MaxBatchFiles:          101,
		MaxConcurrentTransfers: 202,
		RetentionSeconds:       303,
		DeliveryTimeoutSeconds: 404,
		MaxPendingSpoolBytes:   505,
	}
	if got := descriptorFileTransferPolicy(target); got != want {
		t.Errorf("descriptorFileTransferPolicy = %+v, want %+v", got, want)
	}

	if got := descriptorFileTransferPolicy(nil); got != (filetransfer.Policy{}) {
		t.Errorf("descriptorFileTransferPolicy(nil) = %+v, want zero Policy", got)
	}
	if got := descriptorFileTransferPolicy(&resolver.FileTransferTarget{}); got != (filetransfer.Policy{}) {
		t.Errorf("descriptorFileTransferPolicy(empty) = %+v, want zero Policy", got)
	}
}
