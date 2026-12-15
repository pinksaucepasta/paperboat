package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/mcpgateway"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	mcpAuditQueue = 2048            // calls held while the server is unreachable; more are dropped and reported
	mcpAuditEvery = 5 * time.Second // upload cadence
)

var errMCPAuditDropped = errors.New("MCP tool-call audit queue full: calls were not recorded")

// mcpAudit uploads the tools/call records of this machine's MCP servers (mcpgateway.Recorder) in batches. Record
// never blocks the request it audits; a failed upload keeps the batch and retries, and a full queue drops calls.
// Failures are captured once per streak and only observed until an upload succeeds again.
type mcpAudit struct {
	post    func(context.Context, string, []byte) (*http.Response, error)
	mu      sync.Mutex
	pending []runtimewire.MCPToolCall
	dropped bool
	failing bool // only Run's goroutine touches it
	wake    chan struct{}
}

func (a *mcpAudit) fail(ctx context.Context, stage, code string, err error) {
	if a.failing {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "mcp_gateway", stage, code, err)
		return
	}
	a.failing = true
	errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "mcp_gateway", stage, code, err)
}

func newMCPAudit(post func(context.Context, string, []byte) (*http.Response, error)) *mcpAudit {
	return &mcpAudit{post: post, wake: make(chan struct{}, 1)}
}

func (a *mcpAudit) Record(call mcpgateway.Call) {
	var id [16]byte
	_, _ = rand.Read(id[:])
	outcome := "refused"
	if call.Allowed {
		outcome = "allowed"
	}
	a.mu.Lock()
	if len(a.pending) >= mcpAuditQueue {
		a.dropped = true
		a.mu.Unlock()
		return
	}
	a.pending = append(a.pending, runtimewire.MCPToolCall{EventID: "mcpcall_" + hex.EncodeToString(id[:]), ServerID: call.ServerID, PrincipalID: call.Principal, Tool: call.Tool, Outcome: outcome, At: call.At})
	full := len(a.pending) >= runtimewire.MaximumMCPToolCalls
	a.mu.Unlock()
	if full {
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}
}

// Run uploads until ctx ends.
func (a *mcpAudit) Run(ctx context.Context) {
	defer safego.Report()
	ticker := time.NewTicker(mcpAuditEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// One bounded last upload, so calls made just before the daemon stops are not lost.
			// shortcut: not joined by the runtime's shutdown, which usually outlasts it; make mcpAudit a runtime
			// Component if calls made in the last seconds before a stop go missing.
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			for a.flush(final) {
			}
			cancel()
			return
		case <-ticker.C:
		case <-a.wake:
		}
		for a.flush(ctx) {
		}
	}
}

// flush uploads one batch and reports whether a full one remains.
func (a *mcpAudit) flush(ctx context.Context) bool {
	a.mu.Lock()
	batch := a.pending[:min(len(a.pending), runtimewire.MaximumMCPToolCalls)]
	dropped := a.dropped
	a.dropped = false
	a.mu.Unlock()
	if dropped {
		a.fail(ctx, "audit_queue", "queue_full", errMCPAuditDropped)
	}
	if len(batch) == 0 {
		return false
	}
	if err := a.upload(ctx, batch); err != nil {
		a.fail(ctx, "audit_upload", "service_failed", err)
		return false
	}
	a.failing = a.failing && dropped
	a.mu.Lock()
	a.pending = a.pending[len(batch):]
	more := len(a.pending) >= runtimewire.MaximumMCPToolCalls
	a.mu.Unlock()
	return more
}

func (a *mcpAudit) upload(ctx context.Context, batch []runtimewire.MCPToolCall) error {
	body, err := json.Marshal(runtimewire.MCPToolCallsRequest{Calls: batch})
	if err != nil {
		return err
	}
	resp, err := a.post(ctx, runtimewire.HostMCPToolCallsPath, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusBadRequest {
		// The server refused the batch whole (a server this machine no longer publishes, a deleted caller): retrying
		// cannot succeed, so it is reported and dropped rather than blocking every later call.
		a.fail(ctx, "audit_refused", "invalid_request", errorreport.HTTPStatusFailure(resp))
		return nil
	}
	if resp.StatusCode != http.StatusNoContent {
		return errorreport.HTTPStatusFailure(resp)
	}
	return nil
}
