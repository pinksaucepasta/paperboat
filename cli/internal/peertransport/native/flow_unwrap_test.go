package native_test

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
)

// A refusal after admission (managed SSH on an offline or resumed stream) finds the stream's flow through the wrapper.
func TestMarkDeniedSeesThroughOfflineAndResumeConn(t *testing.T) {
	usage, err := bandwidth.Open(filepath.Join(t.TempDir(), "usage.json"), &usageSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer usage.Close(context.Background())
	path := func(string) bandwidth.Path { return bandwidth.Path{Mode: "direct"} }
	for name, wrap := range map[string]func(net.Conn) net.Conn{
		"offline": func(c net.Conn) net.Conn { return &native.OfflineConn{Conn: c} },
		"resume":  func(c net.Conn) net.Conn { return &native.ResumeConn{Conn: c} },
	} {
		client, host := net.Pipe()
		metered := usage.Wrap(host, bandwidth.Binding{AccessSessionID: "a", StreamID: "s", Consumer: "ssh"}, path)
		if !bandwidth.MarkDenied(wrap(metered), "login_not_allowed") {
			t.Errorf("%s: MarkDenied did not find the metered stream", name)
		}
		_ = client.Close()
		_ = metered.Close()
	}
}
