package machineguard

import (
	"errors"
	"net"
)

// User mode is Unix only: on Windows the guard always has its firewall rules.
func checkedListener(listener net.Listener, _ string, _ int) (net.Listener, error) {
	return nil, errors.Join(errors.New("the machine guard checks callers itself only on Unix"), listener.Close())
}

func lastRefusedCaller() string { return "" }
