//go:build darwin

package service

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"testing"
)

const nativeDarwinHealthPortEnv = "PAPERBOAT_NATIVE_SERVICE_HEALTH_PORT"

func nativeDarwinHealthAddress(port string) (string, error) {
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return "", fmt.Errorf("invalid native Darwin health port %q", port)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(portNumber)), nil
}

func TestNativeLaunchdServiceProcess(t *testing.T) {
	if os.Getenv("PAPERBOAT_NATIVE_SERVICE_CHILD") != "1" {
		t.Skip("native service child only")
	}
	if os.Getenv("PAPERBOAT_NATIVE_SERVICE_ROLE") == "updater" {
		select {}
	}
	address, err := nativeDarwinHealthAddress(os.Getenv(nativeDarwinHealthPortEnv))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Addr: address, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"live":true}`))
	})}
	listener, err := net.Listen("tcp4", server.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}
