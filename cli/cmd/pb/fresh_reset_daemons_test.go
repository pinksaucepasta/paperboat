package main

import (
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// A reset or re-pair without systemd must stop the old supervisor and terminal daemons, or the new pairing finds
// the old supervisor running and starts none for the new machine.
func TestFreshEnrollmentStopsTheOldSupervisor(t *testing.T) {
	original, had := os.LookupEnv(usermode.Env)
	os.Unsetenv(usermode.Env)
	t.Cleanup(func() {
		if had {
			os.Setenv(usermode.Env, original)
		} else {
			os.Unsetenv(usermode.Env)
		}
	})
	var calls []string
	step := func(name string) func() error { return func() error { calls = append(calls, name); return nil } }
	if err := stopFreshEnrollmentDaemons(step("service"), step("supervisor"), step("foreground")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "foreground,service,supervisor" { // P-10: the terminal daemon holds the socket
		t.Fatalf("stopped %q", got)
	}
	calls = nil
	t.Setenv(usermode.Env, "1")
	if err := stopFreshEnrollmentDaemons(step("service"), step("supervisor"), step("foreground")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "service,supervisor" {
		t.Fatalf("under the supervisor: stopped %q", got)
	}
}
