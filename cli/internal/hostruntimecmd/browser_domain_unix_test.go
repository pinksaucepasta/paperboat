//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ConfigureBrowserDomain runs `sudo pb __runtime-service browser-domain`: the root step must take that operation (it
// answered "unknown service operation" from 7e7743aea6 on, so pb local-access could not set up browser HTTPS on Linux
// or macOS). An invalid request is refused by the decoder, before anything changes.
func TestServiceCommandTakesBrowserDomain(t *testing.T) {
	previous := runningAsRoot
	runningAsRoot = func() bool { return true }
	t.Cleanup(func() { runningAsRoot = previous })
	err := runServiceCommand(context.Background(), []string{"browser-domain"}, strings.NewReader(`{"owner":"1000","domain":""}`), nil, nil)
	var usage serviceUsageError
	if errors.As(err, &usage) || err == nil || !strings.Contains(runtimeFailureMessage(err), "invalid browser domain request") {
		t.Fatalf("browser-domain = %v, want the request decoded and refused as invalid", err)
	}
}
