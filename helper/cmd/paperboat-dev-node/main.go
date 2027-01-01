// Command paperboat-dev-node is the node of `make dev` (server/cmd/paperboat-dev): one edge and one relay, run by the
// supervisor of a real node (helper/internal/selfhost) without Docker images. It is in no release.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	state := flag.String("state", "", "the node's directory")
	binaries := flag.String("binaries", "", "the directory of paperboat-edge and paperboat-relay")
	settings := flag.String("settings", "", "the file with the installation settings")
	loopback := flag.String("loopback", "", "an address whose ports 80 and 443 also lead to the node; empty: none")
	flag.Parse()
	raw, err := os.ReadFile(*settings)
	if err != nil {
		return err
	}
	var config selfhost.Config
	if err := json.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("read %s: %w", *settings, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	host, _, err := net.SplitHostPort(config.Listen)
	if err != nil {
		return fmt.Errorf("the listen address of the node: %w", err)
	}
	if *loopback != "" {
		for _, port := range []string{"80", "443"} {
			listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(*loopback, port))
			if err != nil {
				return fmt.Errorf("the node needs port %s of this computer: %w", port, err)
			}
			context.AfterFunc(ctx, func() { _ = listener.Close() })
			go func() { defer safego.Report(); forward(ctx, listener, net.JoinHostPort(host, port)) }()
		}
	}
	return selfhost.RunBinaries(ctx, *state, *binaries, config, os.Stderr)
}

// forward passes every connection of listener on to target.
func forward(ctx context.Context, listener net.Listener, target string) {
	for {
		visitor, err := listener.Accept()
		if err != nil {
			return // closed: the node ends
		}
		go func() {
			defer safego.Report()
			defer visitor.Close()
			node, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", target)
			if err != nil {
				return // the edge is starting; the browser asks again
			}
			defer node.Close()
			var both sync.WaitGroup
			for _, way := range [][2]net.Conn{{node, visitor}, {visitor, node}} {
				both.Go(func() {
					defer safego.Report()
					_, _ = io.Copy(way[0], way[1])
					_ = way[0].(*net.TCPConn).CloseWrite()
				})
			}
			both.Wait()
		}()
	}
}
