//go:build windows

package hostruntimecmd

import (
	"context"
	"flag"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// The native composed service test (hostruntime/service, role "port-check") runs this under the enrolled account.
var task39NativePortCheck = flag.Bool("task39-native-port-check", false, "check the current enrolled Windows account's existing managed SSH listener")

// A bootstrap retry on an installed machine finds the port held by its own PaperboatSshd; the real SCM and listener
// query must accept that listener instead of refusing the retry as a port conflict.
func TestWindowsBootstrapPortRetryOnNativeInstance(t *testing.T) {
	if !*task39NativePortCheck {
		t.Skip("requires an installed task-owned Windows account")
	}
	sid, err := currentWindowsSID()
	if err != nil || sid == "S-1-5-18" {
		t.Fatalf("requires enrolled user token: %v", err)
	}
	config := windowsOpenSSHBootstrapConfig(windowsopenssh.DefaultConfig(nil), "")
	if err := windowsopenssh.CheckPortAvailable(config.Port); err == nil {
		t.Fatal("native retry check requires the installed listener")
	}
	if err := checkWindowsBootstrapSSHPort(context.Background(), config); err != nil {
		t.Fatal(err)
	}
}
