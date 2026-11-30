//go:build darwin || linux

package localapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

type dropsServiceFake struct{ diagnosticServiceFake }

func (*dropsServiceFake) ReportingDrops(context.Context) (procdiag.Report, error) {
	return procdiag.Report{Daemon: &procdiag.Drops{LogsRateLimited: 12}}, nil
}

func TestClientReadsReportingDrops(t *testing.T) {
	for name, test := range map[string]struct {
		service DiagnosticService
		want    bool
	}{"with counts": {&dropsServiceFake{}, true}, "a service without them": {&diagnosticServiceFake{}, false}} {
		t.Run(name, func(t *testing.T) {
			socket := filepath.Join(localAPITestDir(t), "api.sock")
			server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), Diagnostics: test.service, AuthorizeDiagnostics: func(Peer) bool { return true }})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx) }()
			defer func() { cancel(); <-done }()
			waitForSocket(t, socket)
			client, err := NewClient(socket, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			report, err := client.ReportingDrops(t.Context())
			if test.want != (err == nil) || test.want && (report.Daemon == nil || report.Daemon.LogsRateLimited != 12) {
				t.Fatalf("report=%+v err=%v", report, err)
			}
		})
	}
}
