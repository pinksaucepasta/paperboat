package rootupdate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// gatePath is the host child's work-socket route to the worker's update gate (localapi.UpdateGatePath).
const gatePath = "/v1/local/update-gate"

// drainLimit bounds how long the admitted file transfers may take to finish before a swap (old supplied installs
// waited 35 s); canaryLimit bounds the running version's health probe.
const (
	drainLimit  = 35 * time.Second
	canaryLimit = 10 * time.Second
)

// GateFunc sends one request to the worker's update gate.
type GateFunc func(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error)

// ErrGateRefused means the gate answered and refused (a transfer that did not finish, a failed health probe).
var ErrGateRefused = errors.New("the Paperboat host refused the update")

// ErrGateDrainTimeout comes with ErrGateRefused when the refusal is only that open transfers did not end in time.
var ErrGateDrainTimeout = errors.New("open file transfers did not end in time")

// ErrGateNotReady means the host child's worker cannot answer the gate yet (a host-child handover is under way:
// hostdproto.ErrUpdateGateNotReady). DrainForSwap asks each gate operation again for up to gateReadyLimit.
var ErrGateNotReady = errors.New("the Paperboat host is still starting")

// WaitingForHandover is the one line DrainForSwap's caller shows while it waits for a host-child handover.
const WaitingForHandover = "Waiting for the Paperboat host to finish restarting (it is handing over to its new process) before the update; this takes up to 2 minutes."

// gateReadyLimit bounds the wait for a starting host child's gate: the retired generation serves on for at most
// hostdTakeoverLimit (2 minutes) before the new one owns the runtime listener alone. Variables for tests.
var (
	gateReadyLimit = 2 * time.Minute
	gateReadyPoll  = 500 * time.Millisecond
)

// HostGate asks the host child over the work socket (statedir.WorkSocket / WorkPipe; owner as for HostBusy).
func HostGate(owner string) GateFunc {
	client := &http.Client{Timeout: drainLimit + 10*time.Second, Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dialWork(ctx, owner) },
		DisableKeepAlives: true,
	}}
	return func(ctx context.Context, gateRequest hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error) {
		body, err := json.Marshal(gateRequest)
		if err != nil {
			return hostdproto.UpdateGateResponse{}, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat"+gatePath, bytes.NewReader(body))
		if err != nil {
			return hostdproto.UpdateGateResponse{}, err
		}
		response, err := client.Do(request)
		if err != nil {
			return hostdproto.UpdateGateResponse{}, err
		}
		defer response.Body.Close()
		answer, _ := io.ReadAll(io.LimitReader(response.Body, 8<<10))
		if response.StatusCode == http.StatusConflict {
			var refusal struct {
				Code    string `json:"code"`
				Message string `json:"message"` // localapi writeError's body
			}
			_ = json.Unmarshal(answer, &refusal)
			if refusal.Code == localapi.UpdateGateDrainTimeoutCode {
				return hostdproto.UpdateGateResponse{}, fmt.Errorf("%w: %w", ErrGateRefused, ErrGateDrainTimeout)
			}
			return hostdproto.UpdateGateResponse{}, fmt.Errorf("%w: %s", ErrGateRefused, refusal.Message)
		}
		if response.StatusCode == http.StatusServiceUnavailable {
			var unavailable struct {
				Code, Message string
			}
			if json.Unmarshal(answer, &unavailable) == nil && unavailable.Code == localapi.UpdateGateNotReadyCode {
				return hostdproto.UpdateGateResponse{}, fmt.Errorf("%w: %s", ErrGateNotReady, unavailable.Message)
			}
		}
		if response.StatusCode != http.StatusOK {
			return hostdproto.UpdateGateResponse{}, fmt.Errorf("the update gate answered %d", response.StatusCode)
		}
		var result hostdproto.UpdateGateResponse
		return result, json.Unmarshal(answer, &result)
	}
}

// DrainForSwap fences new file transfers and waits for the admitted ones to finish before the running version is
// replaced, so a swap never cuts a transfer (old prepareInstallMaintenance, 5de27f71b6 install_unix.go:341; the
// canary probe of the running version is old workerupdate Candidate). The worker started after the swap serves
// transfers again. A gate that does not answer means no host child runs: nothing to drain. A refusal is an error;
// abort reopens admission when the swap does not happen. from == to (a reinstall or repair of the same version)
// restarts the host child all the same, so it is drained too.
// waiting, when set, gets one line the first time the gate is not ready (a host-child handover): pb install prints it,
// the updater logs it, so a wait of up to gateReadyLimit is never silent.
func DrainForSwap(ctx context.Context, gate GateFunc, from, to, digest string, waiting func(string)) (abort func(), err error) {
	abort = func() {}
	if gate == nil || from == "" {
		return abort, nil
	}
	digest = strings.ToLower(digest) // a release's signed digest may be upper case; the gate takes lower
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return abort, err
	}
	toldWaiting := false
	callFrom := func(base context.Context, request hostdproto.UpdateGateRequest, limit time.Duration) (hostdproto.UpdateGateResponse, error) {
		request.TransactionID, request.Version, request.ManifestSHA256 = "update-"+hex.EncodeToString(random), to, digest
		// A handover under way (the other generation's worker took the call on the shared runtime listener, or ours has
		// not bound its gate) is asked again, for every operation: it is neither "no host" nor a refusal, and the
		// worker refuses such a call before it changes any state.
		deadline := time.Now().Add(gateReadyLimit)
		for {
			callCtx, cancel := context.WithTimeout(base, limit+5*time.Second)
			response, err := gate(callCtx, request)
			cancel()
			if !errors.Is(err, ErrGateNotReady) || !time.Now().Before(deadline) {
				return response, err
			}
			if !toldWaiting && waiting != nil {
				toldWaiting = true
				waiting(WaitingForHandover)
			}
			select {
			case <-base.Done():
				return response, err
			case <-time.After(gateReadyPoll):
			}
		}
	}
	call := func(request hostdproto.UpdateGateRequest, limit time.Duration) (hostdproto.UpdateGateResponse, error) {
		return callFrom(ctx, request, limit)
	}
	target, err := call(hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget}, readyCallTimeout)
	if errors.Is(err, ErrGateNotReady) {
		return abort, fmt.Errorf("the Paperboat host did not finish starting within %s; try again in a minute: %w", gateReadyLimit, err)
	}
	if errors.Is(err, ErrGateRefused) {
		return abort, fmt.Errorf("the Paperboat host refused to start the update: %w", err)
	}
	if err != nil {
		return abort, nil // no host child or worker answers: nothing is admitted, nothing to drain
	}
	binding := target.Target
	probe := hostdproto.UpdateGateRequest{Path: "/healthz", ExpectedStatus: http.StatusOK, Samples: 3, TimeoutMillis: canaryLimit.Milliseconds(), ExpectedTarget: &binding}
	candidate := probe
	candidate.Operation = hostdproto.UpdateGateCandidate
	if _, err := call(candidate, canaryLimit); err != nil {
		return abort, fmt.Errorf("the running version failed its health probe before the update: %w", err)
	}
	abort = func() {
		rollback := probe
		rollback.Operation, rollback.PreviousVersion = hostdproto.UpdateGateRollback, from
		// Best effort, and also after the caller's context ended (a cancelled update must not keep transfers
		// refused until the gate's 30-minute lease runs out).
		_, _ = callFrom(context.WithoutCancel(ctx), rollback, canaryLimit)
	}
	drain := hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateDrain, PreviousVersion: from, TimeoutMillis: drainLimit.Milliseconds(), ExpectedTarget: &binding}
	if _, err := call(drain, drainLimit); err != nil {
		abort()
		return func() {}, fmt.Errorf("file transfers in progress did not finish within %s; try again when they are done: %w", drainLimit, err)
	}
	return abort, nil
}

// DrainForRestart is DrainForSwap for an operation that restarts the host child on the running build (pb doctor
// --repair): the build is its own target, named by the running executable's digest.
func DrainForRestart(ctx context.Context, gate GateFunc, waiting func(string)) (abort func(), err error) {
	if gate == nil {
		return func() {}, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return func() {}, err
	}
	file, err := os.Open(executable)
	if err != nil {
		return func() {}, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return func() {}, err
	}
	return DrainForSwap(ctx, gate, buildinfo.Version, buildinfo.Version, hex.EncodeToString(hash.Sum(nil)), waiting)
}
