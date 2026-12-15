// Package mcpgateway applies an MCP server's tool allowlist on the machine that publishes it, to every request that
// reaches the server through Paperboat: edge streams of its tunnel route (tunnelmanager) and peer-network
// connections to its loopback port (pb mcp connect, hostruntime/server). Each tools/call is recorded for the audit
// log: who, which server, which tool, allowed or refused; never arguments or results.
package mcpgateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/boundedread"
	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// Policy is one MCP server's gate. AllowedTools nil lets every tool through.
type Policy struct {
	ServerID     string
	AllowedTools []string
}

// Call is one audited tools/call.
type Call struct {
	ServerID  string
	Principal string
	Tool      string
	Allowed   bool
	At        time.Time
}

// Recorder takes audited calls; it must not block.
type Recorder interface {
	Record(Call)
}

// Gate checks request's body against policy for principal. It records every tools/call. When a call is refused it
// returns the JSON-RPC answer to send instead (and the request must not be forwarded); otherwise it replaces the
// body with exactly what was checked.
func Gate(request *http.Request, policy Policy, principal string, recorder Recorder) ([]byte, error) {
	// Streamable HTTP sends JSON-RPC only in POST bodies; GET (the server's SSE stream) and DELETE (session end)
	// carry none, and a body on them is refused rather than forwarded unchecked.
	// An upgraded connection (WebSocket) would carry JSON-RPC past this check.
	if len(request.Header.Values("Upgrade")) > 0 {
		return mcpgate.InvalidResponse(), nil
	}
	if request.Method != http.MethodPost {
		if request.ContentLength != 0 {
			return mcpgate.InvalidResponse(), nil
		}
		return nil, nil
	}
	if request.Body == nil {
		return mcpgate.InvalidResponse(), nil
	}
	body, err := boundedread.All(request.Body, mcpgate.MaxRequestBytes)
	_ = request.Body.Close()
	if err != nil {
		return mcpgate.InvalidResponse(), nil
	}
	decision, err := mcpgate.Check(body, policy.AllowedTools)
	if errors.Is(err, mcpgate.ErrInvalidRequest) {
		return mcpgate.InvalidResponse(), nil
	}
	if err != nil {
		return nil, err
	}
	now := serverclock.Now().UTC() // the server refuses calls stamped too far from its own clock
	for _, call := range decision.Calls {
		if recorder != nil {
			recorder.Record(Call{ServerID: policy.ServerID, Principal: principal, Tool: call.Tool, Allowed: call.Allowed, At: now})
		}
	}
	if decision.Refusal != nil {
		return decision.Refusal, nil
	}
	request.Body = io.NopCloser(bytes.NewReader(decision.Body))
	request.ContentLength = int64(len(decision.Body))
	request.Header.Set("Content-Length", strconv.Itoa(len(decision.Body)))
	return nil, nil
}

// WriteRefusal answers a refused request with its JSON-RPC body (HTTP 200, as MCP servers answer JSON-RPC errors).
func WriteRefusal(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// Dial opens a connection to the MCP server's origin (the daemon's loopback-only private dial).
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

// Serve speaks HTTP to one peer-network connection and forwards each request, gated, to the MCP server at origin
// (host:port on loopback). policy is read for every request, so an allowlist change or a revocation seen at a lease
// poll applies to the next request; ok false refuses it. It returns when the connection ends or ctx is done.
// Streaming responses (SSE) flush as they arrive.
func Serve(ctx context.Context, conn net.Conn, origin string, dial Dial, policy func() (Policy, bool), principal string, recorder Recorder) error {
	transport := &http.Transport{Proxy: nil, DialContext: dial, ResponseHeaderTimeout: 2 * time.Minute, MaxIdleConns: 4, IdleConnTimeout: 90 * time.Second}
	defer transport.CloseIdleConnections()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", origin
			r.Out.Host = origin
		},
		FlushInterval: -1,
		Transport:     transport,
	}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			current, ok := policy()
			if !ok {
				http.Error(w, "Paperboat no longer allows this connection to the MCP server.", http.StatusForbidden)
				return
			}
			refusal, err := Gate(r, current, principal, recorder)
			if err != nil {
				http.Error(w, "Paperboat could not check this MCP request.", http.StatusBadGateway)
				return
			}
			if refusal != nil {
				WriteRefusal(w, refusal)
				return
			}
			proxy.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       5 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	listener := &oneConn{conn: conn, done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// oneConn is a listener that yields one connection, then blocks until that connection is closed.
type oneConn struct {
	conn net.Conn
	once sync.Once
	used bool
	done chan struct{}
	mu   sync.Mutex
}

func (l *oneConn) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.used {
		l.used = true
		l.mu.Unlock()
		return &closeNotify{Conn: l.conn, closed: l.closeDone}, nil
	}
	l.mu.Unlock()
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) closeDone()     { l.once.Do(func() { close(l.done) }) }
func (l *oneConn) Close() error   { l.closeDone(); return nil }
func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotify struct {
	net.Conn
	closed func()
}

func (c *closeNotify) Close() error {
	err := c.Conn.Close()
	c.closed()
	return err
}

// Route is how GatedDial serves one dial. Gated: through Serve with the live Policy (ok false refuses each request)
// for Principal. Otherwise raw, wrapped by Track when set (so the bridge can be ended if the port becomes gated).
type Route struct {
	Gated     bool
	Policy    func() (Policy, bool)
	Principal string
	Track     func(net.Conn) net.Conn
}

// Lookup says how a dial to address (for the connection in ctx) is served. It must answer from the authorization
// made for this very connection.
type Lookup func(ctx context.Context, address string) Route

// GatedDial wraps the daemon's private dial. A connection to a port an MCP server publishes is served by Serve over
// an in-memory pipe, so the raw peer-network bridge reaches the origin only through the gate; any other dial is
// unchanged.
func GatedDial(dial Dial, lookup Lookup, recorder Recorder) Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		route := lookup(ctx, address)
		if !route.Gated {
			conn, err := dial(ctx, network, address)
			if err != nil || route.Track == nil {
				return conn, err
			}
			return route.Track(conn), nil
		}
		// Fail before the bridge starts when the server is down, as the raw dial would.
		probe, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		_ = probe.Close()
		bridge, gate := net.Pipe()
		go func() {
			defer safego.Report()
			defer gate.Close()
			_ = Serve(ctx, gate, address, dial, route.Policy, route.Principal, recorder)
		}()
		return bridge, nil
	}
}
