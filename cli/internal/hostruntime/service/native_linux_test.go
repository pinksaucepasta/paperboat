//go:build linux

package service

import (
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The child of the test service listens on a port the test picked for this run (passed in its environment), so a
// run never collides with another process on a fixed one.
const nativeLinuxHealthPortEnv = "PAPERBOAT_NATIVE_SERVICE_HEALTH_PORT"

func nativeLinuxHealthURL(port string) string {
	return "http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz"
}

func TestNativeSystemdServiceProcess(t *testing.T) {
	if os.Getenv("PAPERBOAT_NATIVE_SERVICE_CHILD") != "1" {
		t.Skip("native service child only")
	}
	if os.Getenv("PAPERBOAT_NATIVE_SERVICE_ROLE") == "updater" {
		notifyNativeServiceReady()
		awaitNativeServiceTermination()
		return
	}
	server := &http.Server{Addr: net.JoinHostPort("127.0.0.1", os.Getenv(nativeLinuxHealthPortEnv)), Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"live":true}`))
	})}
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		t.Fatal(err)
	}
	notifyNativeServiceReady()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}

func awaitNativeServiceTermination() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	waitForNativeServiceTermination(signals)
}

func waitForNativeServiceTermination(signals <-chan os.Signal) {
	<-signals
}

func notifyNativeServiceReady() {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return
	}
	if strings.HasPrefix(socket, "@") {
		socket = "\x00" + strings.TrimPrefix(socket, "@")
	}
	connection, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return
	}
	defer connection.Close()
	_, _ = connection.Write([]byte("READY=1\nSTATUS=Paperboat native test ready\n"))
}

func TestWaitForNativeServiceTerminationReturnsOnSignal(t *testing.T) {
	signals := make(chan os.Signal, 1)
	done := make(chan struct{})
	go func() {
		waitForNativeServiceTermination(signals)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("termination wait returned before a signal")
	case signals <- syscall.SIGTERM:
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("termination wait did not return after SIGTERM")
	}
}
