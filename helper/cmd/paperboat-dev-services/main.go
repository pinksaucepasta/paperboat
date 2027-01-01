// Command paperboat-dev-services is what pbh runs beside the server, for `make dev` (server/cmd/paperboat-dev): the file storage
// (Garage) and the error tracker (GlitchTip) in pbh's containers, and the watcher. It is in no release.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/report"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// services is what make dev says on the command line. Secrets come in the environment.
type services struct {
	dir, node, domain, email, server, address, version string
	containers                                         bool
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: paperboat-dev-services settings|run|join|remove (make dev runs it)")
	}
	var s services
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.StringVar(&s.dir, "dir", "", "where the services keep everything")
	flags.StringVar(&s.node, "node", "", "where the node keeps its state")
	flags.StringVar(&s.domain, "domain", "", "the domain of the names")
	flags.StringVar(&s.email, "email", "", "the first account of the error tracker")
	flags.StringVar(&s.server, "server", "", "where the server answers on this computer")
	flags.StringVar(&s.address, "address", "", "where others reach this computer")
	flags.StringVar(&s.version, "version", "", "the version the admin panel shows")
	flags.BoolVar(&s.containers, "containers", false, "there is a Docker for the file storage and the error tracker")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "settings":
		return s.settings(out)
	case "run":
		return s.run(ctx, out)
	case "join":
		return s.join(ctx)
	case "remove":
		return containers.RemoveServices(ctx, s.dir)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// settings prepares both containers and prints what the server, the console and the admin panel need to use them, as pbh gives it.
func (s services) settings(out io.Writer) error {
	storage, err := containers.PrepareStorage(s.dir)
	if err != nil {
		return err
	}
	keys, err := containers.LoadTrackerKeys(s.dir, true)
	if err != nil {
		return err
	}
	host := "errors." + s.domain
	if err := containers.PrepareTracker(s.dir, host, os.Getenv("PAPERBOAT_DEV_TRACKER_DATABASE"), keys); err != nil {
		return err
	}
	server := storage.ServerSettings("s3." + s.domain)
	for name, value := range containers.TrackerSettings(host, keys) {
		server[name] = value
	}
	return json.NewEncoder(out).Encode(map[string]any{"Server": server, "Console": keys.DSN(host, "console"), "Admin": keys.DSN(host, "admin")})
}

// run keeps the containers and the watcher until ctx ends. The containers go on running: this program is only being replaced then, or
// make dev takes them away itself.
func (s services) run(ctx context.Context, out io.Writer) error {
	go func() { defer safego.Report(); s.watch(ctx, out) }()
	if !s.containers {
		<-ctx.Done()
		return nil
	}
	err := s.start(ctx)
	if errors.Is(err, containers.ErrHostNetwork) {
		if runtime.GOOS == "darwin" {
			err = fmt.Errorf("%w. In Docker Desktop open Settings, Resources, Network, turn on \"Enable host networking\" and restart Docker", err)
		}
		return errors.Join(err, containers.WritePrivateFile(filepath.Join(s.dir, "state"), []byte(err.Error())))
	}
	if err != nil {
		return err
	}
	if err := containers.WritePrivateFile(filepath.Join(s.dir, "state"), []byte("ready")); err != nil {
		return err
	}
	containers.KeepServices(ctx, s.dir, s.email, out)
	return nil
}

func (s services) start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	const parts = 2
	done := make(chan error, parts)
	go func() {
		defer safego.Report()
		done <- func() error {
			if err := containers.StartStorage(ctx, s.dir); err != nil {
				return err
			}
			return containers.StorageAnswers(ctx)
		}()
	}()
	go func() {
		defer safego.Report()
		done <- func() error {
			if err := containers.StartTracker(ctx, s.dir, s.email); err != nil {
				return err
			}
			return containers.GiveTrackerPassword(ctx, s.dir, os.Getenv("PAPERBOAT_DEV_TRACKER_PASSWORD"))
		}()
	}()
	for range parts {
		if err := <-done; err != nil {
			return explained(err)
		}
	}
	return nil
}

// explained adds the last line a container said.
func explained(err error) error {
	if exit := (*containers.ChildExit)(nil); errors.As(err, &exit) && exit.LastLine != "" {
		return fmt.Errorf("%w: %s", err, exit.LastLine)
	}
	return err
}

// askEvery is how often pbh asks the server what to do.
const askEvery = time.Minute

// ask asks the server for work as pbh does on every machine: a report comes only every 5 minutes, and a machine that is quiet for
// longer than 3 is shown as stopped. An update is not for make dev, so what the server answers is dropped.
func (s services) ask(ctx context.Context, m containers.Machine, out io.Writer) {
	defer safego.Report()
	for {
		if _, err := m.AskUpdate(ctx, s.dir, installation.UpdateReport{Version: s.version}); err != nil && ctx.Err() == nil {
			fmt.Fprintln(out, "asking the server for work failed:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(askEvery):
		}
	}
}

// watch reports this computer to the server and watches the server, from the moment join added it.
func (s services) watch(ctx context.Context, out io.Writer) {
	for ctx.Err() == nil {
		m, err := containers.LoadMachine(s.dir)
		if err == nil && len(m.Parts) > 0 {
			client, err := m.Client(s.dir, 30*time.Second)
			if err != nil {
				fmt.Fprintln(out, "the watcher does not run:", err)
				return
			}
			go s.ask(ctx, m, out)
			report.Run(ctx, report.Options{MachineID: m.ID, Key: m.Key, ServerURL: m.ServerURL, Address: m.Address, Client: client, Parts: m.Parts, Version: s.version, StateDir: s.dir, NodeDir: s.node, Out: out})
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// join adds this computer to the installation with the code of the server.
func (s services) join(ctx context.Context) error {
	name, err := os.Hostname()
	if err != nil || strings.TrimSpace(name) == "" {
		name = "make dev"
	}
	_, err = containers.JoinInstallation(ctx, s.dir, containers.Machine{ServerURL: "https://api." + s.domain, Loopback: s.server},
		os.Getenv("PAPERBOAT_DEV_JOIN"), name, s.address, s.version, "", "", "")
	return err
}
