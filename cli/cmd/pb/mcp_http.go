package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The local HTTP mode. A server on this computer's loopback address is reachable by every web page the person opens and
// by every other user of the computer, so each request needs the token, a loopback Host (a page that rebinds its own
// name to 127.0.0.1 still sends that name) and, when a browser sent it, a loopback Origin (MCP 2026-07-28, transports:
// "Servers MUST validate the Origin header").

const mcpHTTPPath = "/mcp"

const mcpMinToken = 32

// mcpTokenEnv names the variable that holds the person's own token. No process pb mcp starts gets it.
const mcpTokenEnv = "PB_MCP_TOKEN"

func serveMCPHTTP(ctx context.Context, server *mcp.Server, address, token string, notices io.Writer) error {
	listener, err := listenLoopback(address)
	if err != nil {
		return err
	}
	header := "the token in PB_MCP_TOKEN" // the person has that one already: never print it
	if token == "" {
		token = rand.Text() + rand.Text()
		header = token + "\nAnyone with this token can use your Paperboat sign-in through this server. It changes each time; set PB_MCP_TOKEN to keep one."
	} else if len(token) < mcpMinToken {
		listener.Close()
		return usageError{err: errors.New("short PB_MCP_TOKEN"), publicMessage: fmt.Sprintf("PB_MCP_TOKEN must be at least %d characters.", mcpMinToken)}
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		SessionTimeout: time.Hour, PropagateRequestCancellation: true,
	})
	mux := http.NewServeMux()
	mux.Handle(mcpHTTPPath, guardMCPHTTP(token, handler))
	web := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	fmt.Fprintf(notices, "Paperboat MCP server: http://%s%s\nHeader for your agent: Authorization: Bearer %s\nCtrl+C stops it.\n", listener.Addr(), mcpHTTPPath, header)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		grace, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = web.Shutdown(grace)
		_ = web.Close()
	}()
	if err := web.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("the local MCP server stopped: %w", err)
	}
	<-stopped
	return nil
}

// listenLoopback listens on a loopback address only: these tools must never be on a network.
func listenLoopback(address string) (net.Listener, error) {
	refuse := func(why string) error {
		return usageError{err: errors.New("invalid --http address"), publicMessage: "--http takes an address of this computer with a port, such as 127.0.0.1:7340: " + why + "."}
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, refuse("the port is missing")
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return nil, refuse("other addresses could be reached from a network")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, usageError{err: err, publicMessage: "Could not listen on " + address + ": " + err.Error() + ". Choose another port."}
	}
	return listener, nil
}

// loopbackHost reports whether a Host header or an Origin's host names this computer itself.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func guardMCPHTTP(token string, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			http.Error(w, "this server answers only to its local address", http.StatusForbidden)
			return
		}
		if origins := r.Header.Values("Origin"); len(origins) > 0 {
			origin, err := url.Parse(origins[0])
			if len(origins) > 1 || err != nil || origin.Host == "" || !loopbackHost(origin.Host) {
				http.Error(w, "web pages from other sites cannot use this server", http.StatusForbidden)
				return
			}
		}
		scheme, given, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		got := sha256.Sum256([]byte(strings.TrimSpace(given)))
		if !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "the token pb mcp printed is missing or wrong", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
