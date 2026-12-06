//go:build darwin || linux || windows

package runtime

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// A stopped machine has no worker behind hostd; its failure domain (a release check's target) is still answered, so
// the updater can resolve its cohort and update it (update matrix S2/S5 P3). listen points nowhere: a proxied call fails.
func TestProcessOwnerAnswersTheUpdateTargetWithoutTheWorker(t *testing.T) {
	owner := &ProcessOwner{listen: "127.0.0.1:1", machineID: "mch_01"}
	response, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil || response.Target != standaloneTarget("mch_01") {
		t.Fatalf("target = %+v, %v; want the standalone binding without the worker", response.Target, err)
	}
	if _, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateCandidate, nil)); err == nil {
		t.Fatal("a mutating gate operation was answered without the worker")
	}
}
