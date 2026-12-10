//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// A busy SSH port is accepted on a bootstrap retry only when the holder is exactly Paperboat's PaperboatSshd: the slot
// pb.exe with the shim arguments as LocalSystem (windowsopenssh's owned-image predicate), and its sshd.exe child
// listening on both loopback families. Anything else keeps the port conflict.
func TestWindowsBootstrapPortRetryRequiresExactInstalledService(t *testing.T) {
	config := windowsOpenSSHBootstrapConfig(windowsopenssh.DefaultConfig(nil), "")
	sshd := filepath.Join(config.InstallRoot, "sshd.exe")
	health := windowsopenssh.ServiceHealth{
		Service: windowsopenssh.ServiceRecord{Name: config.ServiceName, Exists: true, State: "Running", ProcessID: 501, PathName: `"` + config.ServiceExecutable + `" daemon __windows-sshd-service`, StartName: "LocalSystem"},
		Listeners: []windowsopenssh.ListenerRecord{
			{Address: "127.0.0.1", Port: config.Port, ProcessID: 502, ParentProcessID: 501, ExecutablePath: sshd},
			{Address: "::1", Port: config.Port, ProcessID: 502, ParentProcessID: 501, ExecutablePath: sshd},
		},
	}
	busy := errors.New("port occupied")
	for _, test := range []struct {
		name    string
		mutate  func(*windowsopenssh.ServiceHealth)
		allowed bool
	}{
		{name: "own listener", allowed: true},
		{name: "foreign service", mutate: func(h *windowsopenssh.ServiceHealth) { h.Service.Name += "other" }},
		{name: "stopped service", mutate: func(h *windowsopenssh.ServiceHealth) { h.Service.State = "Stopped" }},
		{name: "foreign arguments", mutate: func(h *windowsopenssh.ServiceHealth) { h.Service.PathName += " other" }},
		{name: "foreign wrapper", mutate: func(h *windowsopenssh.ServiceHealth) {
			h.Service.PathName = `"` + config.ServiceExecutable + `.other" daemon __windows-sshd-service`
		}},
		{name: "foreign account", mutate: func(h *windowsopenssh.ServiceHealth) { h.Service.StartName = `.\alice` }},
		{name: "foreign child", mutate: func(h *windowsopenssh.ServiceHealth) { h.Listeners[0].ParentProcessID++ }},
		{name: "foreign executable", mutate: func(h *windowsopenssh.ServiceHealth) { h.Listeners[0].ExecutablePath += ".other" }},
		{name: "wildcard", mutate: func(h *windowsopenssh.ServiceHealth) { h.Listeners[0].Address = "0.0.0.0" }},
		{name: "missing family", mutate: func(h *windowsopenssh.ServiceHealth) { h.Listeners = h.Listeners[:1] }},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := health
			value.Listeners = append([]windowsopenssh.ListenerRecord(nil), health.Listeners...)
			if test.mutate != nil {
				test.mutate(&value)
			}
			err := checkWindowsBootstrapSSHPortWith(context.Background(), config, func(uint16) error { return busy }, func(_ context.Context, config windowsopenssh.Config, result windowsopenssh.Result) (windowsopenssh.ServiceHealth, error) {
				return value, windowsopenssh.ValidateLoopbackHealth(value, config, result)
			})
			if (err == nil) != test.allowed {
				t.Fatalf("allowed=%t error=%v", test.allowed, err)
			}
			if !test.allowed && !errors.Is(err, busy) {
				t.Fatalf("lost port conflict: %v", err)
			}
		})
	}
	if err := checkWindowsBootstrapSSHPortWith(context.Background(), config, func(uint16) error { return nil }, func(context.Context, windowsopenssh.Config, windowsopenssh.Result) (windowsopenssh.ServiceHealth, error) {
		t.Fatal("unused port must not require an installed service")
		return windowsopenssh.ServiceHealth{}, nil
	}); err != nil {
		t.Fatal(err)
	}
}
