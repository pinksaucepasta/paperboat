//go:build load

package e2e

// TestCapacityRun answers "do N machines fit on these hosts" (tools/loadtest/run-capacity.sh limits the containers): N machines
// at rest with the edges that poll and report their carriers, a server restart under them, and a busy hour on top. Every
// request is the real one, signed as pb signs it. A machine at rest sends what a quiet live machine sent (2026-12-22, 52
// requests in 15 minutes) as far as cli still sends it: one held events wait, the hourly net under the topics, its network
// configuration and its daemon's machine list. What a topic announces is asked for when it moves (told).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/leasedispatch"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/routeobservation"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

const (
	capacityEdgeEpoch      = "fleet-edge-epoch-0123456789"
	capacityEdgeCredential = "capacity-edge-control-credential-0123456789abcdef"
	capacityEdges          = 3
	capacityEdgePoll       = 5 * time.Second // the edge's runtime carrier interval
)

// How often an unchanged machine asks although nothing told it to: its worker and its signed-in daemon.
const (
	capacityHourly  = time.Hour        // machineevents.DefaultFallbackInterval, runtimeObservationHeartbeat, healthyRecheck in cli
	capacityNetwork = 20 * time.Minute // peertransport/tailnet IdleRefresh
)

type capacityCall struct {
	count, failed int
	bytes         int64
	took          []time.Duration
	failures      map[string]int // by status and error code
}

var capacityErrorCode = regexp.MustCompile(`"code":"[a-z_]+"(,"message":"[^".]*)?`)

type capacity struct {
	base   string
	client *http.Client
	mu     sync.Mutex
	calls  map[string]*capacityCall
	fleet  map[string]fleetMachine
	down   atomic.Bool // the server is stopped on purpose: a refused connection is not a failure
	backAt []atomic.Int64
	brakes sync.Map // machine id to *capacityBrake
	second sync.Map // unix second to *atomic.Int64: the requests sent in it
}

// capacityBrake is controlbackoff.Transport in cli: after a maintenance answer a computer sends nothing until the server's
// Retry-After, then asks with one request, and only then with all of its own.
type capacityBrake struct {
	until  atomic.Int64
	asking sync.Mutex
}

type capacityBrakeKey struct{}

func (c *capacity) awaitMaintenance(ctx context.Context, m fleetMachine) *capacityBrake {
	known, _ := c.brakes.LoadOrStore(m.id, new(capacityBrake))
	b := known.(*capacityBrake)
	for ctx.Err() == nil && b.until.Load() != 0 {
		b.asking.Lock()
		if until := b.until.Load(); until != 0 {
			if sleepFor(ctx, time.Until(time.Unix(0, until))); ctx.Err() == nil {
				if status, _ := c.do(context.WithValue(ctx, capacityBrakeKey{}, b), "maintenance question", http.MethodGet, "/v1/client-configuration", nil, func(*http.Request) {}); status != 0 && status < 500 {
					b.until.Store(0)
				}
			}
		}
		b.asking.Unlock()
	}
	return b
}

func (c *capacity) reset() { c.mu.Lock(); c.calls = map[string]*capacityCall{}; c.mu.Unlock() }

func (c *capacity) do(ctx context.Context, name, method, path string, body []byte, prepare func(*http.Request)) (int, []byte) {
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		panic(err)
	}
	prepare(request)
	started := time.Now()
	sent, _ := c.second.LoadOrStore(started.Unix(), new(atomic.Int64))
	sent.(*atomic.Int64).Add(1)
	response, err := c.client.Do(request)
	status, raw := 0, []byte(nil)
	if err == nil {
		status = response.StatusCode
		raw, _ = io.ReadAll(response.Body)
		response.Body.Close()
		if b, _ := ctx.Value(capacityBrakeKey{}).(*capacityBrake); b != nil && status == http.StatusServiceUnavailable && bytes.Contains(raw, []byte(`"code":"maintenance"`)) {
			wait, _ := strconv.Atoi(response.Header.Get("Retry-After"))
			b.until.Store(time.Now().Add(time.Duration(wait) * time.Second).UnixNano())
		}
	}
	if ctx.Err() != nil || (status == 0 && c.down.Load()) {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	call := c.calls[name]
	if call == nil {
		call = &capacityCall{}
		c.calls[name] = call
	}
	call.count++
	call.bytes += int64(len(raw))
	call.took = append(call.took, time.Since(started))
	if status == 0 || status >= 400 {
		call.failed++
		code := capacityErrorCode.FindString(string(raw))
		if err != nil { // without the address, which names a port
			code = err.Error()[strings.LastIndex(err.Error(), ": ")+1:]
		}
		if call.failures == nil {
			call.failures = map[string]int{}
		}
		call.failures[strconv.Itoa(status)+" "+code]++
	}
	return status, raw
}

// machine sends one signed request; body gets the operation id the proof names.
func (c *capacity) machine(ctx context.Context, m fleetMachine, name, method, path string, body func(operation string) any) (int, []byte) {
	return c.operation(ctx, m, name, method, path, "op-"+m.id+"-"+strconv.FormatInt(rand.Int64(), 36), "", body)
}

func (c *capacity) operation(ctx context.Context, m fleetMachine, name, method, path, operation, etag string, body func(operation string) any) (int, []byte) {
	ctx = context.WithValue(ctx, capacityBrakeKey{}, c.awaitMaintenance(ctx, m))
	proofBody := []byte(nil)
	if body != nil {
		proofBody, _ = json.Marshal(body(operation))
	}
	return c.do(ctx, name, method, path, proofBody, func(r *http.Request) {
		r.Header.Set("X-Paperboat-Machine-Proof", fleetProofFor(m, method, path, proofBody, operation))
		r.Header.Set("Idempotency-Key", operation)
		r.Header.Set("X-Paperboat-Machine-Identity", m.token)
		r.Header.Set("Authorization", "Bearer "+m.token)
		r.Header.Set("Content-Type", "application/json")
		if etag != "" {
			r.Header.Set("If-Match", etag)
		}
	})
}

// launches answers for the edges and the machines behind them: the server sends each new temporary tunnel there. The machine accepts it
// and reports it ready as soon as the server has seen every edge serve it (tunnel/endpoint_carrier.go in cli).
func (c *capacity) launches(ctx context.Context, t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:443")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var launch leasedispatch.Request
		if err := json.NewDecoder(r.Body).Decode(&launch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m, known := c.fleet[launch.OwnerMachineID]
		if !known || r.URL.Path != "/v1/tunnel-launches" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(leasedispatch.Outcome{Schema: launch.Schema, Kind: launch.Kind, TunnelID: launch.TunnelID, OperationID: launch.OperationID, State: "accepted", Generation: launch.ExpectedGeneration})
		go func() {
			for wait := 250 * time.Millisecond; ctx.Err() == nil; wait = min(2*wait, 2*time.Second) {
				status, _ := c.operation(ctx, m, "temporary tunnel ready", http.MethodPost, "/v1/tunnels/"+launch.TunnelID+"/readiness", launch.OperationID, launch.LeaseETag, func(string) any {
					return map[string]any{"owner_machine_id": m.id, "owner_session_id": launch.OwnerSessionID, "allocation_state": "ready", "edge_state": "ready", "origin_state": "ready"}
				})
				if status < 300 && status != 0 {
					return
				}
				sleepFor(ctx, wait)
			}
		}()
	})}
	go func() { <-ctx.Done(); server.Close() }()
	go func() {
		_ = server.ServeTLS(listener, os.Getenv("PAPERBOAT_FLEET_EDGE_CERT"), os.Getenv("PAPERBOAT_FLEET_EDGE_KEY"))
	}()
}

func (c *capacity) browser(ctx context.Context, m fleetMachine, name, method, path string, body []byte) (int, []byte) {
	return c.do(ctx, name, method, path, body, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: m.cookie})
		r.AddCookie(&http.Cookie{Name: auth.DevCSRFCookieName, Value: m.cookie})
		r.Header.Set(auth.CSRFHeaderName, m.cookie)
		r.Header.Set("Origin", loadOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", "busy-"+strconv.FormatInt(rand.Int64(), 36)+strconv.FormatInt(rand.Int64(), 36))
	})
}

// attach renews m's carriers and returns when it asks again, as the daemon does (runtimeattachment/pacing.go in cli).
func (c *capacity) attach(ctx context.Context, m fleetMachine) time.Duration {
	_, raw := c.machine(ctx, m, "carrier-attachment", http.MethodPost, runtimewire.HostPath, func(operation string) any {
		return runtimewire.Request{OperationID: operation, ProcessID: "process_" + m.id, WorkerGeneration: 1, InstallationGeneration: 1, RuntimeListenPort: 38080, Capabilities: []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}}
	})
	var answer struct {
		Data struct {
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"data"`
	}
	wait := capacityHourly
	if json.Unmarshal(raw, &answer) == nil && !answer.Data.ExpiresAt.IsZero() {
		wait = max(time.Second, min(wait, time.Until(answer.Data.ExpiresAt)/2))
	}
	return backoff.Spread(wait)
}

func (c *capacity) observe(ctx context.Context, m fleetMachine) { c.observePorts(ctx, m, nil) }

var capacityStarted = time.Now().UTC().Truncate(time.Second)

// observePorts reports the machine with the ports it announces; nil leaves them out.
func (c *capacity) observePorts(ctx context.Context, m fleetMachine, ports []machineservices.Port) {
	c.machine(ctx, m, "runtime-observations", http.MethodPost, "/v1/runtime-observations", func(string) any {
		now := time.Now().UTC()
		body := map[string]any{"environment_id": m.env, "resource_id": m.id, "reporter_version": "fleet-sim", "sampled_at": now,
			"runtime_diagnostics": map[string]any{"capabilities": []string{"file_receive", "tunnel_host", "terminal_host", "session_host", "ssh_host"},
				"worker_generation": 1, "os_boot_id": "boot-" + m.id, "worker_service_scope": "user", "connector_state": "ready", "connector_generation": 1, "observed_at": now}}
		if ports != nil {
			body["machine_services"] = machineservices.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-0123456789abcdef", StartedAt: capacityStarted,
				Generation: now.UnixMicro(), Services: ports, UDPServices: []machineservices.Port{}}
		}
		return body
	})
}

// hourly is what a quiet machine still asks for although nothing changed, beside its carriers and its network.
func (c *capacity) hourly(ctx context.Context, m fleetMachine) {
	c.observe(ctx, m)
	c.tunnels(ctx, m)
	c.machine(ctx, m, "stored-transfers", http.MethodGet, "/v1/machine/stored-transfers", nil)
	c.machine(ctx, m, "lan-requests", http.MethodGet, "/v1/runtime-lan-requests", nil)
	c.services(ctx, m)
	c.machines(ctx, m)
}

func (c *capacity) tunnels(ctx context.Context, m fleetMachine) {
	c.machine(ctx, m, "endpoint-tunnels", http.MethodPost, runtimewire.HostTunnelsPath, func(operation string) any { return runtimewire.TunnelsRequest{OperationID: operation} })
}

func (c *capacity) network(ctx context.Context, m fleetMachine) {
	c.machine(ctx, m, "peer-network-config", http.MethodPost, "/v1/machine-peer-network/config", func(operation string) any { return map[string]any{"operation_id": operation} })
}

func (c *capacity) services(ctx context.Context, m fleetMachine) {
	c.browser(ctx, m, "daemon GET /v1/machine-services", http.MethodGet, "/v1/machine-services", nil)
}

func (c *capacity) machines(ctx context.Context, m fleetMachine) {
	c.browser(ctx, m, "daemon GET /v1/machines", http.MethodGet, "/v1/machines", nil)
}

// told is what the machine's worker and its signed-in daemon ask for when a topic moved.
func (c *capacity) told(ctx context.Context, m fleetMachine, topics map[string]int64) {
	moved := func(names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { _, ok := topics[name]; return ok })
	}
	if moved("config", "recording_policy", "machine_access", "tunnels") {
		c.observe(ctx, m)
	}
	if moved("tunnels") {
		c.attach(ctx, m)
	}
	if moved("tunnels") {
		c.tunnels(ctx, m)
	}
	if moved("peer_network") {
		c.network(ctx, m)
	}
	if moved("inventory", "machine_access", "presence") {
		c.machines(ctx, m)
	}
	if moved("machine_services") {
		c.services(ctx, m)
	}
	if moved("edges") { // edgesChangedSpread
		sleepFor(ctx, rand.N(2*time.Minute))
		c.attach(ctx, m)
	}
}

func (c *capacity) hold(ctx context.Context, index int, m fleetMachine) {
	topics := map[string]int64{}
	for _, name := range []string{"machine_access", "peer_network", "tunnels", "config", "inventory", "private_routes", "machine_services", "recording_policy", "stored_files", "team_inbox", "lan_requests", "edges", "presence"} {
		topics[name] = 0
	}
	delay, settled := time.Duration(0), false
	for ctx.Err() == nil {
		c.awaitMaintenance(ctx, m)
		started := time.Now()
		status, raw := c.machine(ctx, m, "events-wait", http.MethodPost, "/v1/machine-events/wait", func(string) any { return map[string]any{"topics": topics} })
		if status == http.StatusOK || status == http.StatusNoContent {
			c.backAt[index].CompareAndSwap(0, started.UnixNano())
			delay = 0 // after a short break only what moved is read again (machineevents.shortBreak)
			var answer struct {
				Topics map[string]int64 `json:"topics"`
			}
			if json.Unmarshal(raw, &answer) == nil {
				for name, generation := range answer.Topics {
					topics[name] = generation
				}
				if settled { // the first answer says where every topic is
					go c.told(ctx, m, answer.Topics)
				}
				settled = true
			}
			continue
		}
		// machineevents.retryDelay: the first retry is spread over [1 s, 6 s), later ones double up to 30 s plus half.
		if delay == 0 {
			delay = time.Second
			sleepFor(ctx, time.Second+time.Duration(rand.Int64N(int64(5*time.Second))))
			continue
		}
		delay = min(delay*2, 30*time.Second)
		sleepFor(ctx, delay+time.Duration(rand.Int64N(int64(delay/2)+1)))
	}
}

func sleepFor(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// edge polls and reports as an edge does: its carriers and their readiness every 5 s, its endpoint routes held 25 s.
func (c *capacity) edge(ctx context.Context, node string) {
	capabilities := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints, runtimewire.CapabilityEndpointDeltas}
	post := func(name, path string, request any) (int, []byte) {
		body, _ := json.Marshal(request)
		return c.do(ctx, name, http.MethodPost, path, body, func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+capacityEdgeCredential+node)
			r.Header.Set("X-Paperboat-Edge-Node-ID", node)
			r.Header.Set("X-Paperboat-Edge-Process-Epoch", capacityEdgeEpoch)
			r.Header.Set("Content-Type", "application/json")
		})
	}
	observe := func(observations []runtimewire.Observation) (stale []string) {
		_, raw := post("edge carrier-observations", runtimewire.EdgeObservePath, runtimewire.EdgeRequest{NodeID: node, ProcessEpoch: capacityEdgeEpoch, Observations: observations})
		var answer runtimewire.ObservationAnswer
		_ = json.Unmarshal(raw, &answer)
		return answer.StaleRouteIDs
	}
	tunnelsChanged := make(chan struct{}, 1)
	go c.edgeTunnels(ctx, node, post, tunnelsChanged)
	go func() {
		since, tunnelsAt := "", ""
		for ctx.Err() == nil {
			status, raw := post("edge endpoint-admissions", runtimewire.EdgeEndpointPullPath, runtimewire.EdgeRequest{NodeID: node, ProcessEpoch: capacityEdgeEpoch, Capabilities: capabilities, Since: since, WaitMilliseconds: 25_000})
			var answer runtimewire.Snapshot
			if status == http.StatusOK && json.Unmarshal(raw, &answer) == nil && answer.Cursor != "" {
				since = answer.Cursor
				if answer.TunnelsChangedAt != "" && answer.TunnelsChangedAt != tunnelsAt {
					tunnelsAt = answer.TunnelsChangedAt
					select {
					case tunnelsChanged <- struct{}{}:
					default:
					}
				}
				var ready []runtimewire.Observation
				if answer.Carriers != nil {
					for _, carrier := range *answer.Carriers {
						for _, a := range carrier.Admissions() {
							ready = append(ready, runtimewire.Observation{RouteID: a.Binding.RouteID, AttachmentGeneration: a.AttachmentGeneration, SessionID: a.Binding.SessionID, Ready: true})
						}
					}
				}
				for batch := range slices.Chunk(ready, 500) {
					observe(batch)
				}
			}
			sleepFor(ctx, 200*time.Millisecond)
		}
	}()
	// What the edge reports is what changed, everything every 2 minutes, and that it is there every 30 s (RuntimeCarrierWorker.observe).
	held, reported, since := map[string]runtimewire.Observation{}, map[string]runtimewire.Observation{}, ""
	var fullAt, reportAt time.Time
	for ctx.Err() == nil {
		started := time.Now()
		status, raw := post("edge carrier-admissions", runtimewire.EdgePullPath, runtimewire.EdgeRequest{NodeID: node, ProcessEpoch: capacityEdgeEpoch, Capabilities: capabilities, Since: since})
		var answer runtimewire.Snapshot
		if status == http.StatusOK && json.Unmarshal(raw, &answer) == nil && answer.Admissions != nil {
			if answer.Complete {
				clear(held)
			}
			for _, route := range answer.RemovedRouteIDs {
				delete(held, route)
			}
			for _, a := range *answer.Admissions {
				held[a.Binding.RouteID] = runtimewire.Observation{RouteID: a.Binding.RouteID, AttachmentGeneration: a.AttachmentGeneration, SessionID: a.Binding.SessionID, Ready: true}
			}
			since = answer.Cursor
			full := started.Sub(fullAt) >= 2*time.Minute
			var changed []runtimewire.Observation
			for route, o := range held {
				if full || reported[route] != o {
					changed = append(changed, o)
				}
			}
			reported = maps.Clone(held)
			for batch := range slices.Chunk(changed, 500) {
				for _, route := range observe(batch) {
					delete(reported, route)
				}
			}
			if len(changed) == 0 && started.Sub(reportAt) >= 30*time.Second {
				observe(nil)
			}
			if len(changed) != 0 || started.Sub(reportAt) >= 30*time.Second {
				reportAt = started
			}
			if full {
				fullAt = started
			}
		}
		post("edge private-access", "/v1/edge/private-access/carrier-admissions", map[string]string{"edge_node_id": node, "edge_process_epoch": capacityEdgeEpoch})
		sleepFor(ctx, capacityEdgePoll-time.Since(started))
	}
}

// edgeTunnels is the edge's RouteWorker: it reads its lasting tunnels when told they changed and else every 10 s
// (routeQuietGap) and reports new ones prepared and then ready; every 5 s what the server does not have as ready, and all of
// them every 2 minutes (RouteWorker.reportReady).
func (c *capacity) edgeTunnels(ctx context.Context, node string, post func(name, path string, request any) (int, []byte), changed <-chan struct{}) {
	var held []routeobservation.RouteObservation
	report := func(state string, due func(routeobservation.RouteObservation) bool) {
		var routes []routeobservation.RouteObservation
		for _, o := range held {
			if due(o) {
				o.State, o.ObservedState = state, state
				routes = append(routes, o)
			}
		}
		for batch := range slices.Chunk(routes, 100) {
			post("edge route-observations", "/v1/edge/routes/observations", map[string]any{"edge_node_id": node, "routes": batch})
		}
	}
	var fullAt time.Time // everything is reported again 2 minutes after it, and once after a failed read
	// read is one whole snapshot; pages of different versions are never joined.
	read := func(version string) ([]routeobservation.RouteObservation, string) {
		var routes []routeobservation.RouteObservation
		for cursor, first := "", ""; ; {
			status, raw := post("edge desired-routes", "/v1/edge/routes/desired-state", map[string]string{"edge_node_id": node, "process_epoch": capacityEdgeEpoch, "version": version, "cursor": cursor})
			if status != http.StatusOK {
				fullAt = time.Time{}
			}
			var page struct {
				Unchanged bool                                `json:"unchanged"`
				Version   string                              `json:"version"`
				Next      string                              `json:"next_cursor"`
				Routes    []routeobservation.RouteObservation `json:"routes"`
			}
			if status != http.StatusOK || json.Unmarshal(raw, &page) != nil || page.Unchanged || first != "" && page.Version != first {
				return nil, version
			}
			routes, first, cursor = append(routes, page.Routes...), page.Version, page.Next
			if cursor == "" {
				return routes, first
			}
		}
	}
	version, readAt := "", time.Time{}
	for ctx.Err() == nil {
		fresh := func(routeobservation.RouteObservation) bool { return false }
		if time.Since(readAt) >= 10*time.Second {
			readAt = time.Now()
			if routes, next := read(version); next != version {
				known := map[string]int64{}
				for _, o := range held {
					known[o.AssignmentID+o.ConnectorSessionID] = o.AssignmentGeneration + o.RouteRevision
				}
				fresh = func(o routeobservation.RouteObservation) bool {
					return known[o.AssignmentID+o.ConnectorSessionID] != o.AssignmentGeneration+o.RouteRevision
				}
				held, version = routes, next
				report("prepared", fresh)
			}
		}
		full := time.Since(fullAt) >= 2*time.Minute
		if full {
			fullAt = time.Now()
		}
		report("ready", func(o routeobservation.RouteObservation) bool { return full || o.ObservedState != "ready" || fresh(o) })
		select {
		case <-ctx.Done():
		case <-changed:
			readAt = time.Time{}
		case <-time.After(capacityEdgePoll):
		}
	}
}

// capacityPages are the lists the console and pb read.
var capacityPages = []string{"/v1/machines?limit=50", "/v1/workspaces", "/v1/machine-services", "/v1/terminal-sessions", "/v1/tunnels"}

// busy adds a busy hour's actions at its own rate until ctx ends: per machine per hour, 60 list reads (console, app and menu
// bar), 2 terminals opened and closed, a dev server started and stopped twice, half a temporary tunnel, half a lasting one, and 30 minutes of a metered
// stream (one usage report a minute). only names the one activity to add, empty adds all.
func (c *capacity) busy(ctx context.Context, fleet []fleetMachine, wg *sync.WaitGroup, only string) {
	every := func(name string, perMachineHour float64, action func(fleetMachine)) {
		if only != "" && only != name {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			interval := time.Duration(float64(time.Hour) / (perMachineHour * float64(len(fleet))))
			var running sync.WaitGroup
			defer running.Wait()
			slots := make(chan struct{}, 2000)
			for next := time.Now(); ctx.Err() == nil; next = next.Add(interval) {
				sleepFor(ctx, time.Until(next))
				select {
				case slots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				running.Go(func() { defer func() { <-slots }(); action(fleet[rand.IntN(len(fleet))]) })
			}
		}()
	}
	every("lists", 60, func(m fleetMachine) {
		path := capacityPages[rand.IntN(len(capacityPages))]
		c.browser(ctx, m, "GET "+strings.Split(path, "?")[0], http.MethodGet, path, nil)
	})
	every("terminal", 2, func(m fleetMachine) {
		status, raw := c.browser(ctx, m, "terminal create", http.MethodPost, "/v1/machines/"+m.id+"/terminal-sessions", []byte(`{"name":"busy"}`))
		var created struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if status < 300 && json.Unmarshal(raw, &created) == nil && created.Data.ID != "" {
			c.observe(ctx, m) // the host reports the terminal it started, and that it ended
			c.browser(ctx, m, "terminal close", http.MethodPost, "/v1/machines/"+m.id+"/terminal-sessions/"+created.Data.ID+"/close", []byte(`{}`))
			c.observe(ctx, m)
		}
	})
	every("dev server", 4, func(m fleetMachine) {
		ports := []machineservices.Port{}
		if rand.IntN(2) == 0 {
			ports = append(ports, machineservices.Port{Port: 3000 + rand.IntN(1000), AddressFamily: "ipv4"})
		}
		c.observePorts(ctx, m, ports)
	})
	every("temporary tunnel", 0.5, func(m fleetMachine) {
		expires := time.Now().UTC().Add(time.Hour)
		c.machine(ctx, m, "temporary tunnel create", http.MethodPost, "/v1/tunnels", func(string) any {
			return map[string]any{"lease": map[string]any{"owner_machine_id": m.id, "owner_session_id": "busy_" + strconv.FormatInt(rand.Int64(), 36), "owner_session_kind": "local_lease"},
				"origin": map[string]any{"scheme": "http", "address": "127.0.0.1:3000"}, "access_mode": "public", "expires_at": expires}
		})
	})
	every("tunnel", 0.5, func(m fleetMachine) {
		c.machine(ctx, m, "tunnel create", http.MethodPost, "/v1/tunnels", func(string) any {
			return map[string]any{"name": "busy-" + strconv.FormatInt(rand.Int64(), 36), "access_mode": "public", "origin": map[string]any{"scheme": "http", "address": "127.0.0.1:3000"}}
		})
	})
	every("stream", 30, func(m fleetMachine) {
		c.machine(ctx, m, "usage report", http.MethodPost, "/v1/usage/native", func(string) any {
			start := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
			return map[string]any{"reports": []map[string]any{{"access_session_id": m.id, "stream_id": "stream_" + strconv.FormatInt(rand.Int64(), 36), "consumer": "ssh", "mode": "direct", "node_id": "",
				"interval_start": start, "interval_end": start.Add(time.Minute), "upload_bytes": 1000, "download_bytes": 9000, "peer_account_id": m.account}}, "unrecorded_bytes": 0, "expired_bytes": 0, "recording_incomplete": false}
		})
	})
}

// capacityActivities are busy's, each measured alone with PAPERBOAT_CAPACITY_FEATURES=1.
var capacityActivities = []string{"lists", "terminal", "dev server", "temporary tunnel", "tunnel", "stream"}

func capacityMemory(container string) string {
	raw, _ := exec.Command("docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", container).Output()
	return strings.TrimSpace(string(raw))
}

func TestCapacityRun(t *testing.T) {
	base, server, postgres := os.Getenv("PAPERBOAT_FLEET_URL"), os.Getenv("PAPERBOAT_CAPACITY_SERVER"), os.Getenv("PAPERBOAT_FLEET_PG_CONTAINER")
	if base == "" || server == "" || postgres == "" {
		t.Skip("run tools/loadtest/run-capacity.sh")
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: fleetDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	machines, accounts := envInts("PAPERBOAT_FLEET_MACHINES", []int{10000})[0], envInts("PAPERBOAT_FLEET_ACCOUNTS", []int{5000})[0]
	window := time.Duration(envInts("PAPERBOAT_FLEET_SECONDS", []int{60})[0]) * time.Second
	started := time.Now()
	fleet := fleetSeedDatabase(t, store, machines, accounts)
	for _, statement := range []string{
		`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state,desired_version,applied_state,applied_version,created_at,updated_at) SELECT environment_id,environment_id,user_id,'active',1,'ready',1,now(),now() FROM paperboat.user_machines ON CONFLICT DO NOTHING`,
		`INSERT INTO paperboat.control_routes(id,environment_id,connector_id,kind,public_host,managed_public_host,target_host,target_port,desired_state) SELECT 'route_'||id,environment_id,'runtime','runtime_https_wss',replace(id,'_','-')||'.runtime.example.test',replace(id,'_','-')||'.runtime.example.test','127.0.0.1',38080,'attached' FROM paperboat.user_machines ON CONFLICT DO NOTHING`,
		`INSERT INTO paperboat.control_connector_generations(environment_id,machine_id,connector_id,generation,edge_pool,state) SELECT environment_id,id,'runtime',1,'default','pending' FROM paperboat.user_machines ON CONFLICT DO NOTHING`, // as pairing does
		`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key) SELECT sha256(convert_to(id,'UTF8')),user_id,id,'machine',1,1,decode(repeat('00',200),'hex'),sha256(convert_to('key'||id,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('key'||id,'UTF8')) FROM paperboat.user_machines ON CONFLICT DO NOTHING`,
		`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,disco_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at) SELECT user_id,id,'machine',id,1,1,1,sha256(convert_to('key'||id,'UTF8')),sha256(convert_to('disco'||id,'UTF8')),sha256(convert_to(id,'UTF8')),('fd7a:115c:a1e0::'::inet+nextval('paperboat.peer_network_virtual_address_seq')),now(),now() FROM paperboat.user_machines ON CONFLICT DO NOTHING`,
		`SELECT count(*) FROM (SELECT user_id,array_agg(id) ids FROM paperboat.user_machines GROUP BY user_id) u, LATERAL paperboat.ensure_machine_address_leases(u.user_id,u.ids)`,
		`ANALYZE`,
	} {
		if _, err := store.SQL().Exec(statement); err != nil {
			t.Fatalf("%v\n%.200s", err, statement)
		}
	}
	t.Logf("seeded %d machines of %d accounts in %v", machines, accounts, time.Since(started).Round(time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fleetEdges(ctx, t, store, capacityEdges)
	c := &capacity{base: base, calls: map[string]*capacityCall{}, fleet: map[string]fleetMachine{}, backAt: make([]atomic.Int64, machines),
		client: &http.Client{Transport: &http.Transport{MaxIdleConns: 2 * machines, MaxIdleConnsPerHost: 2 * machines, IdleConnTimeout: 90 * time.Second}}}
	for _, m := range fleet {
		c.fleet[m.id] = m
	}
	c.launches(ctx, t)
	var wg sync.WaitGroup
	attached := time.Now()
	attachers := make(chan struct{}, 32)
	var attaching sync.WaitGroup
	for i, m := range fleet {
		attachers <- struct{}{}
		attaching.Go(func() {
			defer func() { <-attachers }()
			c.attach(ctx, m)
			c.observe(ctx, m)                   // the seeded row learns what this machine reports, so its later reports are unchanged
			wg.Go(func() { c.hold(ctx, i, m) }) // at once: a machine nobody hears for 90 seconds goes offline
		})
	}
	attaching.Wait()
	c.report(t, "first attachment of every machine", time.Since(attached), 0, 0, machines)
	var carriers int
	if err := store.SQL().QueryRow(`SELECT count(*) FROM paperboat.runtime_carrier_attachments`).Scan(&carriers); err != nil || carriers < machines {
		t.Fatalf("%d carriers for %d machines (%v): the fixture is wrong and nothing below would count", carriers, machines, err)
	}
	for i := range capacityEdges {
		wg.Go(func() { c.edge(ctx, "fleet_edge_"+strconv.Itoa(i+1)) })
	}
	for i, m := range fleet {
		wg.Go(func() {
			for sleepFor(ctx, rand.N(capacityHourly)); ctx.Err() == nil; sleepFor(ctx, backoff.Spread(capacityHourly)) {
				c.hourly(ctx, m)
			}
		})
		wg.Go(func() {
			for sleepFor(ctx, rand.N(capacityNetwork)); ctx.Err() == nil; sleepFor(ctx, backoff.Spread(capacityNetwork)) {
				c.network(ctx, m)
			}
		})
		wg.Go(func() {
			// The one that follows a first admission after five minutes is left out: this is a fleet that is up.
			for wait := rand.N(capacityHourly); ctx.Err() == nil; {
				sleepFor(ctx, wait)
				wait = c.attach(ctx, m)
			}
		})
		if i%100 == 99 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	measure := func(name string, length time.Duration, during func()) {
		c.reset()
		if _, err := store.SQL().Exec(`SELECT public.pg_stat_statements_reset()`); err != nil {
			t.Error(err)
		}
		// Every phase starts like the time after a checkpoint: the first change of a page writes the whole page to the WAL.
		if _, err := store.SQL().Exec(`CHECKPOINT`); err != nil {
			t.Error(err)
		}
		pg, srv, at := cgroupCores(t, postgres), cgroupCores(t, server), time.Now()
		host, own, throttled := hostSeconds(t), processSeconds(t, "self"), throttledSeconds(t, postgres)
		wal := queryInt(t, store, `SELECT (pg_current_wal_lsn()-'0/0')::bigint`)
		peak, busyPeak := int64(0), int64(0)
		stop := make(chan struct{})
		var sampler sync.WaitGroup
		sampler.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(time.Second):
				}
				var all, active int64
				if store.SQL().QueryRow(`SELECT count(*),count(*) FILTER (WHERE state<>'idle') FROM pg_stat_activity WHERE datname=current_database() AND application_name IS DISTINCT FROM 'capacity'`).Scan(&all, &active) == nil {
					peak, busyPeak = max(peak, all), max(busyPeak, active)
				}
			}
		})
		waits := map[string]int{}
		samples := 0
		sampler.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(100 * time.Millisecond):
				}
				samples += sampleWaits(store, waits)
			}
		})
		if during != nil {
			during()
		}
		sleepFor(ctx, time.Until(at.Add(length)))
		close(stop)
		sampler.Wait()
		elapsed := time.Since(at)
		c.report(t, name, elapsed, (cgroupCores(t, postgres)-pg)/elapsed.Seconds(), (cgroupCores(t, server)-srv)/elapsed.Seconds(), machines)
		t.Logf("CAPACITY %s: database connections peak %d (%d busy, this test's own included), WAL %.0f KB/s, memory server %s, postgres %s",
			name, peak, busyPeak, float64(queryInt(t, store, `SELECT (pg_current_wal_lsn()-'0/0')::bigint`)-wal)/1024/elapsed.Seconds(), capacityMemory(server), capacityMemory(postgres))
		t.Logf("CAPACITY %s: whole test machine %.2f cores, the simulated machines %.2f; postgres held back by its CPU limit %.0f ms/s", name, (hostSeconds(t)-host)/elapsed.Seconds(),
			(processSeconds(t, "self")-own)/elapsed.Seconds(), (throttledSeconds(t, postgres)-throttled)/elapsed.Seconds()*1000)
		// What the server's connections were doing, on average over the samples.
		for _, what := range slices.SortedFunc(maps.Keys(waits), func(a, b string) int { return waits[b] - waits[a] })[:min(40, len(waits))] {
			t.Logf("WAITS %s: %.2f connections  %s", name, float64(waits[what])/float64(max(samples, 1)), what)
		}
		t.Logf("CAPACITY %s: statements took %d ms of database time per second", name, queryInt(t, store, `SELECT round(sum(total_exec_time+total_plan_time)/$1)::bigint FROM public.pg_stat_statements`, elapsed.Seconds()))
		c.walReport(t, store, name, postgres, wal, elapsed)
		// The database is what runs out first: its costliest statements of this phase, per second.
		rows, err := store.SQL().Query(`SELECT format('%s cores %s/s %s per machine-hour %s ms, planning %s ms %s/s  %s',round(((total_exec_time+total_plan_time)/1000/$1)::numeric,3),round((calls/$1)::numeric,1),round((calls/$1*3600/$2)::numeric,1),round(mean_exec_time::numeric,2),round(mean_plan_time::numeric,2),round((plans/$1)::numeric,1),left(regexp_replace(query,'\s+',' ','g'),160)) FROM public.pg_stat_statements ORDER BY total_exec_time+total_plan_time DESC LIMIT 40`, elapsed.Seconds(), float64(machines))
		if err != nil {
			t.Error(err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Error(err)
			}
			t.Logf("BUSIEST %s: %s", name, line)
		}
	}
	for deadline := time.Now().Add(4 * time.Minute); ; sleepFor(ctx, 2*time.Second) {
		waiting := queryInt(t, store, `SELECT count(*) FROM paperboat.runtime_carrier_attachments WHERE ready IS NOT TRUE`)
		if waiting == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the edges did not report %d carriers", waiting)
		}
	}
	sleepFor(ctx, 20*time.Second)
	online := func(when string) {
		if n := queryInt(t, store, `SELECT count(*) FROM paperboat.user_machines WHERE online`); n < int64(machines)*99/100 {
			t.Errorf("%s: only %d of %d machines are online, and an offline one refuses what a busy hour does", when, n, machines)
		}
	}
	online("before the measurement")
	measure("at rest", window, nil)
	if os.Getenv("PAPERBOAT_CAPACITY_REST_ONLY") != "" {
		cancel()
		wg.Wait()
		return
	}
	if os.Getenv("PAPERBOAT_CAPACITY_MAINTENANCE") != "" {
		// What maintenance must leave as it was: who is signed in, which computers exist and which are online.
		kept := func() (rows [4]int64) {
			for i, query := range []string{`SELECT count(*) FROM paperboat.user_machines WHERE online`, `SELECT count(*) FROM paperboat.user_machines`,
				`SELECT count(*) FROM paperboat.sessions WHERE revoked_at IS NULL`, `SELECT count(*) FROM paperboat.peer_network_identities`} {
				rows[i] = queryInt(t, store, query)
			}
			return rows
		}
		peak := func(name string, from time.Time) {
			most, at := int64(0), int64(0)
			c.second.Range(func(second, sent any) bool {
				if n := sent.(*atomic.Int64).Load(); second.(int64) >= from.Unix() && n > most {
					most, at = n, second.(int64)
				}
				return true
			})
			t.Logf("CAPACITY %s: at most %d requests in one second, %d s after the start", name, most, at-from.Unix())
		}
		before := kept()
		var end time.Time
		start := time.Now()
		measure("maintenance on", 200*time.Second, func() {
			start = time.Now()
			if err := maintenance.Set(ctx, store, "", "load test", maintenance.Input{On: true}); err != nil {
				t.Fatal(err)
			}
		})
		peak("maintenance on", start)
		// The longest wait of three minutes, and the 55 seconds the first events wait is held.
		measure("coming back", 245*time.Second, func() {
			for i := range c.backAt {
				c.backAt[i].Store(0)
			}
			end = time.Now()
			if err := maintenance.Set(ctx, store, "", "load test", maintenance.Input{}); err != nil {
				t.Fatal(err)
			}
		})
		peak("coming back", end)
		var back []time.Duration
		for i := range c.backAt {
			if at := c.backAt[i].Load(); at != 0 {
				back = append(back, time.Unix(0, at).Sub(end))
			}
		}
		if slices.Sort(back); len(back) != machines {
			t.Errorf("only %d of %d machines are back", len(back), machines)
		} else {
			t.Logf("CAPACITY coming back: every machine is back; half within %v, 99%% within %v, last %v", back[len(back)/2].Round(time.Second), back[len(back)*99/100].Round(time.Second), back[len(back)-1].Round(time.Second))
		}
		if after := kept(); after != before {
			t.Errorf("online machines, machines, sessions, network identities: %v before, %v after", before, after)
		}
	}
	if os.Getenv("PAPERBOAT_CAPACITY_RESTART") != "0" {
		var up time.Time
		measure("restart", 100*time.Second, func() {
			c.down.Store(true)
			_ = exec.Command("docker", "kill", server).Run()
			sleepFor(ctx, 3*time.Second)
			for i := range c.backAt {
				c.backAt[i].Store(0)
			}
			if out, err := exec.Command("docker", "start", server).CombinedOutput(); err != nil {
				t.Errorf("start: %v %s", err, out)
			}
			for {
				response, err := http.Get(base + "/healthz")
				if err == nil {
					response.Body.Close()
					if response.StatusCode == http.StatusOK {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
			}
			up = time.Now()
			c.down.Store(false)
		})
		var back []time.Duration
		for i := range c.backAt {
			if at := c.backAt[i].Load(); at != 0 {
				back = append(back, max(0, time.Unix(0, at).Sub(up)))
			}
		}
		slices.Sort(back)
		if len(back) > 0 {
			t.Logf("CAPACITY restart: %d of %d machines back; half within %v, 99%% within %v, last %v after the server was ready", len(back), machines, back[len(back)/2].Round(time.Millisecond), back[len(back)*99/100].Round(time.Millisecond), back[len(back)-1].Round(time.Millisecond))
		}
	}
	if os.Getenv("PAPERBOAT_CAPACITY_MAINTENANCE") != "" {
		cancel()
		wg.Wait()
		return
	}
	measureBusy := func(name, only string) {
		busyCtx, stopBusy := context.WithCancel(ctx)
		var busy sync.WaitGroup
		c.busy(busyCtx, fleet, &busy, only)
		sleepFor(ctx, 10*time.Second)
		measure(name, window, nil)
		stopBusy()
		busy.Wait()
	}
	if os.Getenv("PAPERBOAT_CAPACITY_PLANS") != "" { // the plans the busy hour really uses, from one slow statement in 50
		for _, statement := range []string{`ALTER SYSTEM SET auto_explain.log_nested_statements=on`, `ALTER SYSTEM SET auto_explain.sample_rate=0.02`, `ALTER SYSTEM SET auto_explain.log_min_duration='1.5ms'`, `SELECT pg_reload_conf()`} {
			if _, err := store.SQL().Exec(statement); err != nil {
				t.Error(err)
			}
		}
	}
	measureBusy("busy hour", "")
	online("after the busy hour")
	// Created is not enough: the edges must serve it, and a temporary tunnel's machine must have been believed when it said ready.
	sleepFor(ctx, 10*time.Second)
	t.Logf("TUNNELS after the busy hour: %d lasting created, %d served by every edge; %d temporary created, %d reported ready",
		queryInt(t, store, `SELECT count(*) FROM paperboat.endpoints WHERE kind='tunnel'`),
		queryInt(t, store, `SELECT count(DISTINCT e.id) FROM paperboat.endpoints e JOIN paperboat.endpoint_routes r ON r.endpoint_id=e.id WHERE e.kind='tunnel' AND paperboat.endpoint_route_ready(r.id,now(),true)`),
		queryInt(t, store, `SELECT count(*) FROM paperboat.tunnel_leases`), queryInt(t, store, `SELECT count(*) FROM paperboat.tunnel_leases WHERE edge_state='ready'`))
	if os.Getenv("PAPERBOAT_CAPACITY_FEATURES") != "" {
		for _, only := range capacityActivities {
			measureBusy("only "+only, only)
		}
	}
	cancel()
	wg.Wait()
	if os.Getenv("PAPERBOAT_CAPACITY_PLANS") == "" {
		return
	}
	// One machine's requests on the idle server, often enough for every kept plan: PostgreSQL logs each plan over 1.5 ms.
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	fleetEdges(ctx, t, store, capacityEdges)
	for _, statement := range []string{`ALTER SYSTEM SET auto_explain.log_analyze=on`, `ALTER SYSTEM SET auto_explain.log_buffers=on`, `ALTER SYSTEM SET auto_explain.sample_rate=1`, `SELECT pg_reload_conf()`} {
		if _, err := store.SQL().Exec(statement); err != nil {
			t.Error(err)
		}
	}
	c.reset()
	for range 8 {
		c.attach(ctx, fleet[0])
		c.hourly(ctx, fleet[0])
		c.network(ctx, fleet[0])
		c.machines(ctx, fleet[0])
		for _, path := range capacityPages {
			c.browser(ctx, fleet[0], "GET "+path, http.MethodGet, path, nil)
		}
	}
	c.report(t, "one at a time on an idle server", time.Second, 0, 0, machines)
}

// walReport logs which statements wrote the WAL since the position from, and its size as pgBackRest stores it (zstd level 3).
func (c *capacity) walReport(t *testing.T, store *db.DB, name, postgres string, from int64, elapsed time.Duration) {
	rows, err := store.SQL().Query(`SELECT format('%s KB/s, %s page copies/s, %s calls/s  %s',round(wal_bytes/1024/$1::numeric,1),round((wal_fpi/$1)::numeric,1),round((calls/$1)::numeric,1),left(regexp_replace(query,'\s+',' ','g'),110)) FROM public.pg_stat_statements WHERE wal_bytes>0 ORDER BY wal_bytes DESC LIMIT 25`, elapsed.Seconds())
	if err != nil {
		t.Error(err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Error(err)
		}
		t.Logf("WAL %s: %s", name, line)
	}
	var files string
	if err := store.SQL().QueryRow(`SELECT coalesce(string_agg(pg_walfile_name('0/0'::pg_lsn+n),' '),'') FROM generate_series($1::numeric+16777216,(pg_current_wal_lsn()-'0/0')-16777216,16777216) n`, from).Scan(&files); err != nil {
		t.Error(err)
		return
	}
	// A checkpoint may have recycled the oldest: only whole files still there count.
	out, err := exec.Command("docker", "exec", postgres, "sh", "-c", `cd "$PGDATA/pg_wal"; n=0; z=0; for f in $1; do [ -f "$f" ] || continue; n=$((n+1)); z=$((z+$(zstd -q -3 -c "$f" | wc -c))); done; echo "$n files of 16 MB, $((z/1024/(n>0?n:1))) KB each after zstd -3"`, "sh", files).CombinedOutput()
	t.Logf("CAPACITY %s: WAL sample %s %v", name, strings.TrimSpace(string(out)), err)
}

// sampleWaits counts what each connection of the server does now: its state, what it waits for (for a lock, the table of the
// row and who holds it) and its statement. It returns 1 for a sample taken.
func sampleWaits(store *db.DB, waits map[string]int) int {
	rows, err := store.SQL().Query(`SELECT concat_ws(' | ',a.state,coalesce(a.wait_event_type||' '||a.wait_event,'on CPU'),
 (SELECT 'row of '||string_agg(DISTINCT l.relation::regclass::text,',') FROM pg_locks l WHERE l.pid=a.pid AND l.locktype='tuple' AND a.wait_event_type='Lock'),
 left(regexp_replace(a.query,'\s+',' ','g'),90),
 CASE WHEN a.wait_event_type='Lock' THEN 'held by '||(SELECT concat_ws(' ',b.state,coalesce(b.wait_event_type||' '||b.wait_event,'on CPU'),left(regexp_replace(b.query,'\s+',' ','g'),60)) FROM pg_stat_activity b WHERE b.pid=(pg_blocking_pids(a.pid))[1]) END)
 FROM pg_stat_activity a WHERE a.datname=current_database() AND a.backend_type='client backend' AND a.state<>'idle' AND a.application_name IS DISTINCT FROM 'capacity'`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	for rows.Next() {
		var what string
		if rows.Scan(&what) == nil {
			waits[what]++
		}
	}
	return 1
}

// hostSeconds is the CPU time the whole test machine has used: database, server and simulated machines share it.
func hostSeconds(t *testing.T) float64 {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	ticks := 0.0
	for i, field := range strings.Fields(line)[1:9] {
		if value, _ := strconv.ParseFloat(field, 64); i != 3 && i != 4 { // idle, iowait
			ticks += value
		}
	}
	return ticks / 100
}

// throttledSeconds is how long the container was stopped because it had used its CPU limit.
func throttledSeconds(t *testing.T, container string) float64 {
	out, err := exec.Command("docker", "exec", container, "awk", "/^throttled_usec/{print $2}", "/sys/fs/cgroup/cpu.stat").Output()
	if err != nil {
		t.Fatalf("read %s cpu.stat: %v", container, err)
	}
	usec, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return usec / 1e6
}

func queryInt(t *testing.T, store *db.DB, query string, args ...any) (n int64) {
	if err := store.SQL().QueryRow(query, args...).Scan(&n); err != nil {
		t.Error(err)
	}
	return n
}

func (c *capacity) report(t *testing.T, name string, elapsed time.Duration, postgres, server float64, machines int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	total, failed := 0, 0
	var lines []string
	for path, call := range c.calls {
		total, failed = total+call.count, failed+call.failed
		slices.Sort(call.took)
		line := fmt.Sprintf("  %-28s %7.1f/s  p50 %6.0f ms  p99 %6.0f ms  %8.0f KB/s  failed %d", path, float64(call.count)/elapsed.Seconds(),
			call.took[len(call.took)/2].Seconds()*1000, call.took[len(call.took)*99/100].Seconds()*1000, float64(call.bytes)/1024/elapsed.Seconds(), call.failed)
		if call.failed > 0 {
			line += fmt.Sprintf(" %v", call.failures)
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	t.Logf("CAPACITY %s: %d machines, %.0f s, %.0f requests/s, %d failed, postgres %.2f cores, server %.2f cores\n%s", name, machines, elapsed.Seconds(), float64(total)/elapsed.Seconds(), failed, postgres, server, strings.Join(lines, "\n"))
}

// fleetProofFor is fleetProof for an operation id the body names too.
func fleetProofFor(m fleetMachine, method, path string, body []byte, operation string) string {
	digest := sha256.Sum256(body)
	now := time.Now().UTC()
	nonce := make([]byte, 16)
	for i := range nonce {
		nonce[i] = byte(rand.Uint32())
	}
	payload, _ := json.Marshal(map[string]any{"machine_id": m.id, "environment_id": m.env, "installation_generation": 1, "operation_id": operation,
		"method": method, "path": path, "body_sha256": base64.RawURLEncoding.EncodeToString(digest[:]), "issued_at": now, "expires_at": now.Add(time.Minute),
		"nonce": base64.RawURLEncoding.EncodeToString(nonce)})
	return signFleetPayload(m, payload)
}
