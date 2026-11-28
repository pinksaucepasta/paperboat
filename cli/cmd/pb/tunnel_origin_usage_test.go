package main

import (
	"errors"
	"strings"
	"testing"
)

func TestSplitTunnelOriginSaysWhatIsWrong(t *testing.T) {
	for value, want := range map[string]string{
		"127.0.0.1:5433":    "tcp://127.0.0.1:5432",
		"ftp://host:21":     "scheme must be",
		"tcp://127.0.0.1":   "host and port",
		"unix://relative":   "absolute path",
		"tcp://u@host:5432": "address is invalid",
	} {
		_, _, err := splitTunnelOrigin(value)
		var usage usageError
		if !errors.As(err, &usage) || !strings.Contains(usage.publicMessage, want) {
			t.Errorf("%s: %v (public %q), want %q", value, err, usage.publicMessage, want)
		}
	}
}
