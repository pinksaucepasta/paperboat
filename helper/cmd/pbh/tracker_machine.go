package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/spf13/cobra"
)

// The error tracker on another machine. That machine joins with a line of "Add server". The server tells its own machine who it is
// (UpdateAnswer.Tracker); pbh here lets it into the tracker's database, nothing else, and leaves what it needs for the server to hand
// over. When that machine never gets ready, or is removed, the server says so in the same way and the database closes again.

// awayTracker is that machine as pbh apply on the server's machine knows it.
type awayTracker struct {
	installation.TrackerMachine
	connection string // of the tracker's database, when pbh runs the database here
	ca         []byte
}

// trackerAway is nil when the error tracker runs here, is the owner's, or is nowhere.
func trackerAway(dir string, file *settings.File) (*awayTracker, error) {
	if trackerIn(file) || ownTracker(file) {
		return nil, nil
	}
	m, err := containers.LoadTrackerMachine(dir)
	if err != nil || m == nil {
		return nil, err
	}
	return &awayTracker{TrackerMachine: *m}, nil
}

// installDatabaseWithGuest is replaced by tests (it installs system packages).
var installDatabaseWithGuest = database.InstallWithGuest

// openDatabase is databaseHere for a tracker elsewhere: it answers the server's connection string.
func openDatabase(ctx context.Context, away *awayTracker, own string, out io.Writer) (string, error) {
	guest, err := guestOf(away.Address, own)
	if err != nil {
		return "", err
	}
	connection, tracker, ca, err := installDatabaseWithGuest(ctx, out, guest)
	if err != nil {
		return "", withMessage("the database could not be opened for the error tracker's machine: "+err.Error(), err)
	}
	away.connection, away.ca = tracker, ca
	return connection, nil
}

// sharedAddresses are private too: VPNs such as Tailscale use them (RFC 6598).
var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

// guestOf finds the address of this machine that the tracker's machine at address can use: the one this machine sends from to get there,
// which is a private one inside a private network. own is where others reach this machine, used across the internet.
func guestOf(address, own string) (database.Guest, error) {
	from, err := netip.ParseAddr(address)
	if err != nil {
		return database.Guest{}, commandError("the error tracker's machine has no IP address: set " + installation.Address + " there and run pbh apply there")
	}
	probe, err := net.Dial("udp", net.JoinHostPort(from.String(), "9")) // sends nothing: it only chooses the way
	if err != nil {
		return database.Guest{}, fmt.Errorf("find the way to the error tracker's machine: %w", err)
	}
	defer probe.Close()
	local, err := netip.ParseAddrPort(probe.LocalAddr().String())
	if err != nil {
		return database.Guest{}, err
	}
	guest := database.Guest{Listen: local.Addr().Unmap(), Reach: local.Addr().Unmap(), From: from.Unmap()}
	if public, err := netip.ParseAddr(own); err == nil && public.Unmap().Is4() == from.Unmap().Is4() && !from.Unmap().IsPrivate() && !sharedAddresses.Contains(from.Unmap()) {
		guest.Reach = public.Unmap()
	}
	return guest, nil
}

// leaveTrackerSetup writes what the tracker's machine asks the server for.
func leaveTrackerSetup(dir, host, email, connection string, away *awayTracker, keys containers.TrackerKeys) error {
	if away.ca == nil { // the database is elsewhere: its authority is a file here
		u, err := url.Parse(connection)
		if err != nil {
			return errors.New("the error tracker's database has no usable connection string") // the error would repeat the password
		}
		query := u.Query()
		if from := query.Get("sslrootcert"); filepath.IsAbs(from) {
			if away.ca, err = os.ReadFile(from); err != nil {
				return err
			}
			query.Del("sslrootcert")
			u.RawQuery = query.Encode()
			connection = u.String()
		}
	}
	made, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	return containers.WriteTrackerSetup(dir, &installation.TrackerSetup{Machine: away.ID, Host: host, Email: email, Connection: connection, CA: away.ca, Keys: made})
}

// trackerSetupWait is how long the tracker's machine waits for the server's: that one asks once a minute and rolls the server out again.
const trackerSetupWait = 15 * time.Minute

// checkReach is replaced by tests (it installs psql and connects).
var checkReach = database.CheckReach

// takeTracker waits for what the server's machine leaves for this one, checks that the database lets it in, and only then prepares the
// tracker here.
func takeTracker(ctx context.Context, dir string, m containers.Machine, pages *containers.ServerConfig, setup *installation.TrackerSetup, out io.Writer) error {
	for deadline := time.Now().Add(trackerSetupWait); setup == nil; {
		if time.Now().After(deadline) {
			return commandError("the server's machine did not open its database for this one; see pbh journal there, then run pbh apply here again")
		}
		steps.Say(out, "Waiting until the server's machine opens its database for this one")
		pause(ctx, 5*time.Second)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var err error
		if _, setup, err = m.PageSettings(ctx, dir); err != nil && !containers.ServerAway(err) { // its database restarts for this machine
			return joinError(err)
		}
	}
	connection, err := containers.TakeTrackerSetup(dir, *setup)
	if err != nil {
		return withMessage("the error tracker could not be set up: "+err.Error(), err)
	}
	steps.Say(out, "Checking the way to the database")
	if err := checkReach(ctx, connection); err != nil {
		where := "the database's machine"
		if u, parsed := url.Parse(connection); parsed == nil {
			where = u.Host
		}
		return withMessage(fmt.Sprintf("this machine cannot reach the database at %s. Let this machine in there, in its firewall and in your cloud provider's, and run pbh apply here again: %s", where, err), err)
	}
	if err := containers.PrepareTrackerFrom(dir, *setup, connection); err != nil {
		return withMessage("the error tracker could not be set up: "+err.Error(), err)
	}
	pages.Tracker, pages.Email = setup.Host, setup.Email
	return nil
}

// trackerRetry is how long the server's machine waits after it could not do what the server said about the tracker's machine.
const trackerRetry = 10 * time.Minute

// trackerTried is there from a try until one works.
const trackerTried = "tracker-tried"

// followTracker has this machine, the server's, do what the server says about the tracker's machine.
func (f *updateFollower) followTracker(ctx context.Context, wanted *installation.TrackerMachine) error {
	now, err := containers.LoadTrackerMachine(f.dir)
	if err != nil {
		return err
	}
	if now == nil && wanted == nil || now != nil && wanted != nil && *now == *wanted {
		return nil
	}
	file, err := loadSettings()
	if err != nil || wanted != nil && (trackerIn(file) || ownTracker(file)) {
		return err
	}
	tried := filepath.Join(f.dir, trackerTried) // a file: applying restarts this service
	if info, err := os.Stat(tried); err == nil && time.Since(info.ModTime()) < trackerRetry {
		return nil
	}
	if err := containers.WritePrivateFile(tried, nil); err != nil {
		return err
	}
	args := []string{"tracker-machine", "--state-dir", f.dir}
	if wanted != nil {
		args = append(args, "--id", wanted.ID, "--address", wanted.Address)
	}
	return runApart(ctx, args...)
}

func trackerMachineCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:    "tracker-machine",
		Short:  "Let the error tracker's machine into the database (started by the service)",
		Long:   `Open the tracker's database for the machine that the server named, or close it without one, and apply. The service starts this when a machine with the error tracker joins or goes. When it fails, everything goes back to what it was.`,
		Hidden: true,
		Args:   noArgsUsage("usage: pbh tracker-machine"),
		RunE: func(cmd *cobra.Command, args []string) error {
			src := cmdFlags{cmd}
			var m *installation.TrackerMachine
			if id := src.flagValue("id"); id != "" {
				m = &installation.TrackerMachine{ID: id, Address: src.flagValue("address")}
			}
			return changeTrackerMachine(cmd.Context(), src.flagValue("state-dir"), m, applyAgain, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	command.Flags().String("id", "", "the machine's ID; without one the database is closed")
	command.Flags().String("address", "", "the machine's IP address")
	return command
}

func applyAgain(ctx context.Context, out io.Writer) error {
	command := exec.CommandContext(ctx, filepath.Join(defaultBinaries, "pbh"), "apply", "--unattended")
	command.Stdout, command.Stderr = out, out
	return command.Run()
}

// changeTrackerMachine keeps m and applies; when that fails it goes back to what was kept before.
func changeTrackerMachine(ctx context.Context, dir string, m *installation.TrackerMachine, apply func(context.Context, io.Writer) error, out io.Writer) error {
	before, err := containers.LoadTrackerMachine(dir)
	if err != nil {
		return err
	}
	if err := containers.SaveTrackerMachine(dir, m); err != nil {
		return err
	}
	failed := apply(ctx, out)
	if failed == nil {
		if err := os.Remove(filepath.Join(dir, trackerTried)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	fmt.Fprintln(out, "The database keeps its former settings: the change for the error tracker's machine failed.")
	return errors.Join(failed, containers.SaveTrackerMachine(dir, before), apply(ctx, out))
}

// trackerPages are the console and admin images whose source maps a tracker on a machine of its own gets.
func trackerPages() ([]string, error) {
	var console, admin string
	if err := releaseImages(map[string]*string{"console": &console, "admin": &admin}); err != nil {
		return nil, err
	}
	return slices.DeleteFunc([]string{console, admin}, func(image string) bool { return strings.TrimSpace(image) == "" }), nil
}
