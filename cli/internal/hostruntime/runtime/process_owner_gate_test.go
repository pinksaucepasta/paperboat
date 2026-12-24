//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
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

// Without a worker (it is restarting), hostd's owner does not invent a target: the lookup fails and is retried.
func TestProcessOwnerWithoutAWorkerAnswersNoTarget(t *testing.T) {
	owner := &ProcessOwner{listen: "127.0.0.1:1"}
	if _, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil)); err == nil {
		t.Fatal("the target was answered without the worker")
	}
}

// Open transfers that outlast the drain reach the updater as that, through the worker's own HTTP answer.
func TestProcessOwnerReadsADrainTimeout(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "open", http.StatusConflict) }))
	defer worker.Close()
	owner := &ProcessOwner{listen: strings.TrimPrefix(worker.URL, "http://"), token: make([]byte, 32)}
	if _, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil)); !errors.Is(err, hostdproto.ErrUpdateGateDrainTimeout) {
		t.Fatalf("err = %v", err)
	}
}

// During a host-child handover both generations' workers accept on the shared runtime listener, each checking its own
// capability: the other one's 403 (or a 404 before the gate is bound) is "not ready", never a refusal. A worker's real
// refusal (503 from its gate) stays one. (S12 downgrade_then_upgrade, CircleCI 4154: refused 2 s after a restart.)
func TestProcessOwnerReadsAnotherWorkersAnswerAsNotReady(t *testing.T) {
	for status, wantNotReady := range map[int]bool{http.StatusForbidden: true, http.StatusNotFound: true, http.StatusServiceUnavailable: false} {
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", status) }))
		owner := &ProcessOwner{listen: strings.TrimPrefix(worker.URL, "http://"), token: make([]byte, 32)}
		_, err := owner.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
		worker.Close()
		if err == nil || errors.Is(err, hostdproto.ErrUpdateGateNotReady) != wantNotReady {
			t.Fatalf("worker answered %d: err = %v, want not ready %v", status, err, wantNotReady)
		}
	}
}
