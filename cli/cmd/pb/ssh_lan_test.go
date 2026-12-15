package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

func lanTestCommand(ctx context.Context, input string) (*cobra.Command, *bytes.Buffer) {
	command := &cobra.Command{}
	command.SetContext(ctx)
	var output bytes.Buffer
	command.SetIn(strings.NewReader(input))
	command.SetOut(&output)
	return command, &output
}

// The proxy flow with a fake opener: OpenSSH's %h and %p (any port) reach the daemon's route table as typed, and the
// stream carries the bytes both ways until the LAN host closes it.
func TestLANSSHProxyCopiesThroughTheStreamTheRouteTableOpens(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan string, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		_, _ = connection.Write([]byte("SSH-2.0-lan-host\r\n"))
		input, _ := io.ReadAll(connection)
		received <- string(input)
	}()
	var opened string
	open := func(ctx context.Context, host string, port uint16) (net.Conn, error) {
		opened = fmt.Sprintf("%s %d", host, port)
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", listener.Addr().String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command, output := lanTestCommand(ctx, "SSH-2.0-OpenSSH_9\r\n")
	if err := lanSSHProxy(command, open, "nas.home.machines.example.test", "2222"); err != nil {
		t.Fatal(err)
	}
	if opened != "nas.home.machines.example.test 2222" || output.String() != "SSH-2.0-lan-host\r\n" {
		t.Fatalf("opened %q, output %q", opened, output.String())
	}
	if got := <-received; got != "SSH-2.0-OpenSSH_9\r\n" {
		t.Fatalf("the LAN host got %q", got)
	}
}

func TestLANSSHProxyExplainsEveryRefusal(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.Join(lanroute.ErrNotRouted, errors.New("local")), "10.20.3.4 is not a published service or inside a published subnet you can reach"},
		{&localapi.RemoteError{StatusCode: 403, Code: lanAccessDeniedCode}, "No access: port 22 of 10.20.3.4 is not allowed by your workspace's access rules"},
		{&localapi.RemoteError{StatusCode: 502, Code: lanNothingAnsweringCode}, "Nothing is answering on port 22 of 10.20.3.4"},
		{&net.OpError{Op: "dial", Net: "unix", Err: errors.New("connection refused")}, "(step: open stream)"},
	} {
		open := func(context.Context, string, uint16) (net.Conn, error) { return nil, c.err }
		command, _ := lanTestCommand(t.Context(), "")
		err := lanSSHProxy(command, open, "10.20.3.4", "22")
		if err == nil || !strings.Contains(err.Error(), c.want) || !errors.Is(err, c.err) {
			t.Errorf("%v: got %v, want %q", c.err, err, c.want)
		}
	}
	command, _ := lanTestCommand(t.Context(), "")
	for _, port := range []string{"0", "x", "70000", ""} {
		if err := lanSSHProxy(command, func(context.Context, string, uint16) (net.Conn, error) { t.Fatal("opened"); return nil, nil }, "10.20.3.4", port); err == nil {
			t.Errorf("port %q accepted", port)
		}
	}
}

func TestLANSSHDirectCheckExitsZeroOnlyToLeaveOpenSSHAlone(t *testing.T) {
	local := func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")} }
	if err := lanSSHDirectCheck("10.20.3.4", "10.20.0.0/16", local); err == nil {
		t.Fatal("a published remote address must go to the proxy (non-zero exit)")
	}
	for _, host := range []string{"10.21.0.1", "192.168.1.5", "example.test"} {
		if err := lanSSHDirectCheck(host, "10.20.0.0/16,192.168.1.0/24", local); err != nil {
			t.Errorf("%s: OpenSSH must connect itself, got %v", host, err)
		}
	}
	var exit exitCodeError
	if err := lanSSHDirectCheck("10.21.0.1", "10.0.0.0/8", local); !errors.As(err, &exit) || exit.Error() != "" {
		t.Fatalf("an unreadable list fails closed, silently: %v", err)
	}
}

func TestPbSSHRawAddressOperandAndArguments(t *testing.T) {
	for operand, want := range map[string]bool{"10.20.3.4": true, "root@10.20.3.4": true, "fd00::1": true, "box": false, "root@box": false, "fe80::1%eth0": false, "nas.home.machines.example.test": false, "a@b@10.0.0.1": false} {
		if got := isLANSSHOperand(operand); got != want {
			t.Errorf("isLANSSHOperand(%q) = %v, want %v", operand, got, want)
		}
	}
	got := strings.Join(lanOpenSSHArguments(`"/opt/pb" __ssh-proxy --host %h --port %p --user "%r"`, netip.MustParseAddr("10.20.3.4"), "root", []string{"-p", "2222", "uptime"}, true), "|")
	if got != `-o|ProxyCommand="/opt/pb" __ssh-proxy --host %h --port %p --user "%r"|root@10.20.3.4|-p|2222|uptime` {
		t.Fatalf("got %s", got)
	}
	if got := strings.Join(lanOpenSSHArguments("pb-proxy", netip.MustParseAddr("10.20.3.4"), "", []string{"uptime"}, false), "|"); got != "-o|ProxyCommand=pb-proxy|10.20.3.4" {
		t.Fatalf("got %s", got)
	}
}

// A LAN host's bytes are only copied: a stream that starts like pb's refusal line is not read as one (that read has no
// bound and would print the host's text as pb's reason).
func TestLANSSHProxyNeverReadsARefusalLineFromTheLANHost(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	const hostile = "PAPERBOAT-REFUSED \x1b]0;owned\x07 no newline here"
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		_, _ = connection.Write([]byte(hostile))
		_ = connection.Close()
	}()
	open := func(ctx context.Context, _ string, _ uint16) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", listener.Addr().String())
	}
	command, output := lanTestCommand(t.Context(), "")
	if err := lanSSHProxy(command, open, "10.20.3.4", "22"); err != nil {
		t.Fatal(err)
	}
	if output.String() != hostile {
		t.Fatalf("the LAN host's bytes must pass through unchanged, got %q", output.String())
	}
}
