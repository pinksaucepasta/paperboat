package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// healthHandler serves the relay's private /readyz and /metrics. Output holds fixed codes only.
func healthHandler(enabled, required bool, serving func() bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		reasons := []string{}
		if !serving() {
			reasons = append(reasons, "not_serving")
		}
		if required && !enabled {
			reasons = append(reasons, reporting.UnconfiguredReason)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if len(reasons) != 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ready": len(reasons) == 0, "failure_codes": reasons, "reporting_enabled": enabled})
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		value := "0"
		if enabled {
			value = "1"
		}
		_, _ = w.Write([]byte("paperboat_reporting_enabled " + value + "\n"))
	})
	return mux
}

// serveHealth opens the health listener and returns its stop. Without an address it listens only where reporting is
// required, so other relays open no new port. The listener never stops a relay: an unusable address is only logged.
func serveHealth(address string, enabled, required bool, serving func() bool, logger *slog.Logger) (stop func()) {
	if address == "" {
		if !required {
			return func() {}
		}
		address = net.JoinHostPort("127.0.0.1", strconv.Itoa(edgeports.RelayHealth))
	}
	listener, err := listenLoopback(address)
	if err != nil {
		logger.Error("relay_health_listener_unavailable", "error", err)
		return func() {}
	}
	server := &http.Server{Handler: healthHandler(enabled, required, serving), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 4 << 10}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	return func() { _ = server.Close(); <-done }
}

func listenLoopback(address string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return nil, errors.New("health address must be a loopback IP and port")
	}
	return net.Listen("tcp", address)
}
