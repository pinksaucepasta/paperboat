//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// A running worker registers the transaction on Target, and Candidate/Drain/Commit require it: hostd must proxy Target
// to the worker, never answer it locally, or a healthy machine's update fails its candidate probe.
func TestProcessOwnerProxiesTheUpdateTargetToARunningWorker(t *testing.T) {
	var calls atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(hostdproto.UpdateGateResponse{Target: standaloneTarget("mch_worker")})
	}))
	defer worker.Close()
	owner := &ProcessOwner{listen: strings.TrimPrefix(worker.URL, "http://")}
	response, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil || calls.Load() != 1 || response.Target != standaloneTarget("mch_worker") {
		t.Fatalf("target = %+v, %v, worker calls %d; want the worker's answer", response.Target, err, calls.Load())
	}
}

// hostd stopped by its owner serves no worker; its gate answers the target from the machine id and refuses the rest.
func TestParkedUpdateGateAnswersOnlyTheTarget(t *testing.T) {
	gate := ParkedUpdateGate("mch_01")
	response, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil || response.Target != standaloneTarget("mch_01") {
		t.Fatalf("parked target = %+v, %v", response.Target, err)
	}
	if _, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateCandidate, nil)); err == nil {
		t.Fatal("a parked hostd answered a mutating gate operation")
	}
	if _, err := ParkedUpdateGate("").HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil)); err == nil {
		t.Fatal("a parked hostd without a machine id answered the target")
	}
}

// Without a worker (it is restarting), hostd's owner does not invent a target: the lookup fails and is retried.
func TestProcessOwnerWithoutAWorkerAnswersNoTarget(t *testing.T) {
	owner := &ProcessOwner{listen: "127.0.0.1:1"}
	if _, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil)); err == nil {
		t.Fatal("the target was answered without the worker")
	}
}
