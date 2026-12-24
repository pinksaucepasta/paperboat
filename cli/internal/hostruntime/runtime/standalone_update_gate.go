//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

var errStandaloneUpdateGate = errors.New("standalone update gate unavailable")

const standaloneUpdateGateSchema = "paperboat.standalone-update-gate/v1"

type standaloneUpdateGateConfig struct {
	MachineID string
	StatePath string
	Health    http.Handler
	Now       func() time.Time
}

type standaloneUpdateGate struct {
	config       standaloneUpdateGateConfig
	mu           sync.Mutex
	transactions map[string]standaloneUpdateTransaction
}

type standaloneUpdateTransaction struct {
	Version     string
	Manifest    string
	Path        string
	Status      int
	Samples     uint16
	Target      hostdproto.UpdateGateTargetBinding
	Created     time.Time
	PolicyBound bool
	Drained     bool
	Committed   bool
	RolledBack  bool `json:",omitempty"`
}

type standaloneUpdateGateDisk struct {
	Schema       string                                 `json:"schema"`
	Transactions map[string]standaloneUpdateTransaction `json:"transactions"`
}

func newStandaloneUpdateGate(config standaloneUpdateGateConfig) (*standaloneUpdateGate, error) {
	if config.MachineID == "" || !filepath.IsAbs(config.StatePath) || config.Health == nil {
		return nil, errStandaloneUpdateGate
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(config.StatePath), 0o700); err != nil {
		return nil, err
	}
	gate := &standaloneUpdateGate{config: config, transactions: make(map[string]standaloneUpdateTransaction)}
	if err := gate.load(); err != nil {
		return nil, err
	}
	return gate, nil
}

func (g *standaloneUpdateGate) target() hostdproto.UpdateGateTargetBinding {
	return standaloneTarget(g.config.MachineID)
}

func standaloneTarget(machineID string) hostdproto.UpdateGateTargetBinding {
	return hostdproto.UpdateGateTargetBinding{Scope: hostdproto.UpdateGateScopeStandalone, MachineID: machineID, FailureDomain: hostdproto.UpdateGateScopeStandalone}
}

func (g *standaloneUpdateGate) HandleUpdateGate(ctx context.Context, request hostdproto.UpdateGateRequest) (response hostdproto.UpdateGateResponse, err error) {
	if g == nil || ctx == nil || request.Validate() != nil {
		return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
	}
	started := time.Now()
	slog.Info("update gate operation started", "operation", request.Operation, "transaction", request.TransactionID)
	defer func() {
		slog.Info("update gate operation ended", "operation", request.Operation, "transaction", request.TransactionID, "duration", time.Since(started), "error", err)
	}()
	if !g.mu.TryLock() {
		// A stability observation holds the gate for its whole window. A target lookup (a release check's failure
		// domain) answers from configuration instead of waiting: queued lookups each kept a hostd socket slot until
		// the slots ran out and the stability gate's next connection failed EPIPE (rollback .12→.13).
		if request.Operation == hostdproto.UpdateGateTarget {
			return hostdproto.UpdateGateResponse{Target: g.target()}, nil
		}
		g.mu.Lock()
	}
	defer g.mu.Unlock()
	g.purge()
	target := g.target()
	if request.Operation != hostdproto.UpdateGateTarget && (request.ExpectedTarget == nil || *request.ExpectedTarget != target) {
		return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
	}
	transaction, exists := g.transactions[request.TransactionID]
	switch request.Operation {
	case hostdproto.UpdateGateTarget:
		if exists {
			// Rollback retries resolve their target before presenting the exact
			// completion receipt. Lookup must remain available after rollback;
			// mutating operations enforce their own terminal-state checks below.
			if transaction.Version != request.Version || transaction.Manifest != request.ManifestSHA256 {
				return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
			}
			return hostdproto.UpdateGateResponse{Target: target}, nil
		}
		if len(g.transactions) >= 128 {
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		g.transactions[request.TransactionID] = standaloneUpdateTransaction{Version: request.Version, Manifest: request.ManifestSHA256, Target: target, Created: g.config.Now().UTC()}
	case hostdproto.UpdateGateCandidate:
		if !exists || (transaction.Committed || transaction.RolledBack) || transaction.Version != request.Version || transaction.Manifest != request.ManifestSHA256 || transaction.Target != target || transaction.PolicyBound && (transaction.Path != request.Path || transaction.Status != request.ExpectedStatus || transaction.Samples != request.Samples) {
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		if err := g.probe(ctx, request); err != nil {
			return hostdproto.UpdateGateResponse{}, err
		}
		transaction.Path, transaction.Status, transaction.Samples, transaction.PolicyBound = request.Path, request.ExpectedStatus, request.Samples, true
		g.transactions[request.TransactionID] = transaction
	case hostdproto.UpdateGateDrain:
		if !exists || (transaction.Committed || transaction.RolledBack) || !transaction.PolicyBound || transaction.Version != request.Version || transaction.Manifest != request.ManifestSHA256 || transaction.Target != target {
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		// Nothing is closed for the restart: the terminals have their own process, and the running generation finishes
		// its transfers and connections next to the new one (Host.DrainLocal).
		transaction.Drained = true
		g.transactions[request.TransactionID] = transaction
	case hostdproto.UpdateGateStability:
		if !exists || transaction.RolledBack || !transaction.PolicyBound || (!transaction.Committed && !transaction.Drained) || transaction.Version != request.Version || transaction.Manifest != request.ManifestSHA256 || transaction.Path != request.Path || transaction.Status != request.ExpectedStatus || transaction.Samples != request.Samples || transaction.Target != target {
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		deadline := g.config.Now().Add(time.Duration(request.WindowMillis) * time.Millisecond)
		for {
			probe := request
			probe.TimeoutMillis = request.IntervalMillis
			if err := g.probe(ctx, probe); err != nil {
				return hostdproto.UpdateGateResponse{}, err
			}
			if !g.config.Now().Before(deadline) {
				break
			}
			timer := time.NewTimer(time.Duration(request.IntervalMillis) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return hostdproto.UpdateGateResponse{}, ctx.Err()
			case <-timer.C:
			}
		}
		if transaction.Committed {
			// Recovery may recheck health after metadata commit and before helper
			// cleanup. The exact terminal receipt needs no new fence or write.
			return hostdproto.UpdateGateResponse{Target: target}, nil
		}
	case hostdproto.UpdateGateRollback:
		// Drain may fail before it records Drained=true. The updater still issues
		// rollback to close that exact transaction and re-probe the unchanged
		// active path. Requiring Drained here strands every such recovery forever.
		if !exists || transaction.Committed || !transaction.PolicyBound || transaction.Version != request.Version || transaction.Manifest != request.ManifestSHA256 || transaction.Path != request.Path || transaction.Status != request.ExpectedStatus || transaction.Samples != request.Samples || transaction.Target != target {
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		if err := g.probe(ctx, request); err != nil {
			return hostdproto.UpdateGateResponse{}, err
		}
		transaction.Drained, transaction.RolledBack = false, true
		g.transactions[request.TransactionID] = transaction
	case hostdproto.UpdateGateCommit:
		if exists && transaction.Committed {
			if transaction.Version == request.Version && transaction.Manifest == request.ManifestSHA256 && transaction.Target == target {
				return hostdproto.UpdateGateResponse{Target: target}, nil
			}
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		if !exists || !transaction.PolicyBound || !transaction.Drained || transaction.Version != request.Version || transaction.Manifest != request.ManifestSHA256 || transaction.Target != target {
			return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
		}
		transaction.Drained, transaction.Committed = false, true
		g.transactions[request.TransactionID] = transaction
	default:
		return hostdproto.UpdateGateResponse{}, errStandaloneUpdateGate
	}
	if err := g.persist(); err != nil {
		if request.Operation == hostdproto.UpdateGateDrain { // not durable, so the helper will not trust it
			transaction.Drained = false
			g.transactions[request.TransactionID] = transaction
		}
		return hostdproto.UpdateGateResponse{}, err
	}
	return hostdproto.UpdateGateResponse{Target: target}, nil
}

func (g *standaloneUpdateGate) probe(ctx context.Context, request hostdproto.UpdateGateRequest) error {
	for range request.Samples {
		recorder := &boundedResponseRecorder{header: make(http.Header), limit: 64 << 10}
		httpRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+request.Path, nil)
		if err != nil {
			return errStandaloneUpdateGate
		}
		httpRequest.RemoteAddr = "127.0.0.1:1"
		g.config.Health.ServeHTTP(recorder, httpRequest)
		if recorder.status != request.ExpectedStatus || recorder.overflow {
			return errStandaloneUpdateGate
		}
	}
	return nil
}

type boundedResponseRecorder struct {
	header   http.Header
	status   int
	written  int
	limit    int
	overflow bool
}

func (r *boundedResponseRecorder) Header() http.Header { return r.header }
func (r *boundedResponseRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *boundedResponseRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.written += len(body)
	if r.written > r.limit {
		r.overflow = true
	}
	return len(body), nil
}

func (g *standaloneUpdateGate) purge() {
	now := g.config.Now()
	for id, transaction := range g.transactions {
		if now.Sub(transaction.Created) > 2*time.Hour { // an update's helper is long gone (MaximumUpdateGateDuration)
			delete(g.transactions, id)
		}
	}
}

func (g *standaloneUpdateGate) persist() error {
	body, err := json.Marshal(standaloneUpdateGateDisk{Schema: standaloneUpdateGateSchema, Transactions: g.transactions})
	if err != nil {
		return err
	}
	return atomicfile.Write(g.config.StatePath, body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

func (g *standaloneUpdateGate) load() error {
	body, err := os.ReadFile(g.config.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || len(body) == 0 || len(body) > 256<<10 {
		return errStandaloneUpdateGate
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	// A file this or another release wrote: fields it does not know are ignored, so an update or a rollback still loads it.
	var disk standaloneUpdateGateDisk
	if decoder.Decode(&disk) != nil || decoder.Decode(&struct{}{}) != io.EOF || disk.Schema != standaloneUpdateGateSchema || len(disk.Transactions) > 128 {
		return errStandaloneUpdateGate
	}
	for id, transaction := range disk.Transactions {
		request := hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget, TransactionID: id, Version: transaction.Version, ManifestSHA256: transaction.Manifest}
		if request.Validate() != nil || transaction.Target != g.target() || transaction.Target.Validate() != nil || transaction.Created.IsZero() || (transaction.Committed || transaction.RolledBack) && transaction.Drained || transaction.Committed && transaction.RolledBack || transaction.Drained && !transaction.PolicyBound {
			return errStandaloneUpdateGate
		}
	}
	g.transactions = disk.Transactions
	return nil
}

var _ hostdproto.UpdateGateHandler = (*standaloneUpdateGate)(nil)
