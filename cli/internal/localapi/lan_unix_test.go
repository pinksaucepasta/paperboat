//go:build linux || darwin

package localapi

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

type lanBrokerFunc struct {
	routes lanroute.Routes
	open   func(string, uint16) (net.Conn, error)
}

func (b lanBrokerFunc) LANRoutes(context.Context) (lanroute.Routes, error) { return b.routes, nil }
func (b lanBrokerFunc) OpenLAN(_ context.Context, host string, port uint16) (net.Conn, error) {
	return b.open(host, port)
}

// The PAC proxy and ssh reach the daemon's LAN table through these two requests: the routes, and one stream whose
// refusals come back as lanroute's errors with the daemon's sentence.
type exitConn struct{ net.Conn }

func (exitConn) ExitNode() string { return "personal/machine_a" }

func TestLocalAPILANRoutesAndStreams(t *testing.T) {
	socket := filepath.Join(localAPITestDir(t), "lan.sock")
	routes := lanroute.Routes{Exit: "  return proxy;\n"}
	broker := lanBrokerFunc{routes: routes, open: func(host string, port uint16) (net.Conn, error) {
		switch host {
		case "nas.home.example.test":
			client, server := net.Pipe()
			go func() { defer server.Close(); _, _ = io.Copy(server, server) }()
			return client, nil
		case "exit.example.org":
			client, server := net.Pipe()
			_ = server.Close()
			return exitConn{client}, nil
		case "db.home.example.test":
			return nil, &lanroute.Refusal{Err: lanroute.ErrNoAccess, Message: "No access to port 5432 of db.home.example.test: an access rule must allow it."}
		case "sso.home.example.test":
			return nil, &lanroute.Refusal{Err: lanroute.ErrSignInDue, Message: "Run `pb login`."}
		case "10.20.0.9":
			return nil, &lanroute.Refusal{Err: lanroute.ErrNotAnswering, Message: "Nothing is answering on port 81 of 10.20.0.9."}
		}
		return nil, &lanroute.Refusal{Err: lanroute.ErrNotRouted, Message: host + " is not a published service."}
	}}
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		LAN:    broker,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.LANRoutes(ctx)
	if err != nil || !reflect.DeepEqual(got, routes) {
		t.Fatalf("routes = %+v, %v", got, err)
	}
	stream, err := client.OpenLAN(ctx, "nas.home.example.test", 22)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte("ssh")); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, 3)
	if _, err := io.ReadFull(stream, echo); err != nil || string(echo) != "ssh" {
		t.Fatalf("echo = %q, %v", echo, err)
	}
	if node := stream.(interface{ ExitNode() string }).ExitNode(); node != "" {
		t.Fatalf("a published service goes through exit node %q", node)
	}
	_ = stream.Close()
	if stream, err = client.OpenLAN(ctx, "exit.example.org", 443); err != nil {
		t.Fatal(err)
	}
	if node := stream.(interface{ ExitNode() string }).ExitNode(); node != "personal/machine_a" {
		t.Fatalf("exit node %q", node)
	}
	_ = stream.Close()

	var refusal *lanroute.Refusal
	if _, err := client.OpenLAN(ctx, "db.home.example.test", 5432); !errors.As(err, &refusal) || !errors.Is(err, lanroute.ErrNoAccess) || refusal.Message != "No access to port 5432 of db.home.example.test: an access rule must allow it." {
		t.Fatalf("no access = %v", err)
	}
	if _, err := client.OpenLAN(ctx, "sso.home.example.test", 22); !errors.As(err, &refusal) || refusal.Err != lanroute.ErrSignInDue || refusal.Message != "Run `pb login`." {
		t.Fatalf("SSO sign-in due = %v", err)
	}
	if _, err := client.OpenLAN(ctx, "10.20.0.9", 81); !errors.Is(err, lanroute.ErrNotAnswering) {
		t.Fatalf("not answering = %v", err)
	}
	if _, err := client.OpenLAN(ctx, "example.org", 443); !errors.Is(err, lanroute.ErrNotRouted) {
		t.Fatalf("not routed = %v", err)
	}
	if _, err := client.OpenLAN(ctx, "", 443); err == nil {
		t.Fatal("empty host accepted")
	}
}
