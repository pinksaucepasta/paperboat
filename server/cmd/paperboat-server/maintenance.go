package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	sharedmaintenance "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

const maintenanceUsage = "usage: paperboat-server maintenance on [-text TEXT] [-until 2h | 2026-05-01T18:00:00Z] | off | status [-config path]"

// maintenanceLimit bounds the database part: with the database gone the command must still finish at once.
const maintenanceLimit = 10 * time.Second

// runMaintenance is the switch for whoever has the machine and not the admin panel. It asks the database first, which
// switches every server; when that does not answer, on writes a file that only this machine's server reads. The
// configuration is not validated: the command must also work where the server does not start.
func runMaintenance(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(maintenanceUsage)
	}
	fs := flag.NewFlagSet("maintenance "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	text := fs.String("text", "", "what people read, at most 500 characters")
	until := fs.String("until", "", "when you expect it to be over: a duration such as 2h, or a time such as 2026-05-01T18:00:00Z")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || args[0] != "on" && (*text != "" || *until != "") {
		return errors.New(maintenanceUsage)
	}
	cfg, err := config.Load(context.Background(), config.LoadOptions{Environment: os.Getenv("PAPERBOAT_ENV"), FilePath: *configPath, LookupEnv: os.LookupEnv, ReadFile: os.ReadFile})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), maintenanceLimit)
	defer cancel()
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	switch args[0] {
	case "on":
		in := maintenance.Input{On: true, Text: *text}
		if in.ExpectedEnd, err = expectedEnd(*until, time.Now()); err != nil {
			return err
		}
		return maintenanceOn(ctx, store, cfg.StateDirectory, in, stdout)
	case "off":
		return maintenanceOff(ctx, store, cfg.StateDirectory, stdout)
	case "status":
		return maintenanceStatus(ctx, store, cfg.StateDirectory, stdout)
	}
	return errors.New(maintenanceUsage)
}

func expectedEnd(until string, now time.Time) (*time.Time, error) {
	if until == "" {
		return nil, nil
	}
	end, err := time.Parse(time.RFC3339, until)
	if d, durationErr := time.ParseDuration(until); durationErr == nil {
		end, err = now.Add(d), nil
	}
	if err != nil || !end.After(now) {
		return nil, errors.New("-until is a duration such as 2h, or a time ahead such as 2026-05-01T18:00:00Z")
	}
	return &end, nil
}

func thisHost() string {
	host, err := os.Hostname()
	if err != nil {
		return "a server"
	}
	return host
}

func maintenanceOn(ctx context.Context, store *db.DB, directory string, in maintenance.Input, stdout io.Writer) error {
	err := maintenance.Set(ctx, store, "", thisHost(), in)
	if err == nil {
		_, err = fmt.Fprintln(stdout, "Maintenance is on for every server. End it with: paperboat-server maintenance off")
		return err
	}
	if errors.Is(err, maintenance.ErrInvalid) {
		return err
	}
	file := maintenance.File{Notice: sharedmaintenance.Notice{Text: sharedmaintenance.Clean(in.Text), ExpectedEnd: in.ExpectedEnd}, Since: time.Now().UTC()}
	if fileErr := maintenance.WriteFile(directory, file); fileErr != nil {
		return fmt.Errorf("maintenance is not on: the database does not answer (%w), and %w", err, fileErr)
	}
	_, err = fmt.Fprintf(stdout, "The database does not answer (%v).\nMaintenance is on for the server of this machine only. Run the same command on every machine that runs a server.\nEnd it on each of them with: paperboat-server maintenance off\n", err)
	return err
}

func maintenanceOff(ctx context.Context, store *db.DB, directory string, stdout io.Writer) error {
	removed, err := maintenance.RemoveFile(directory)
	if err != nil {
		return err
	}
	err = maintenance.Set(ctx, store, "", thisHost(), maintenance.Input{})
	if err == nil && removed {
		err = maintenance.StoreEnd(ctx, store)
	}
	switch {
	case err == nil:
		_, err = fmt.Fprintln(stdout, "Maintenance is off. A machine that was put into it by its own file needs this command too: paperboat-server maintenance status names it.")
	case removed:
		err = fmt.Errorf("this machine's own maintenance is over, but the switch for every server could not be read: %w", err)
	default:
		err = fmt.Errorf("maintenance was not changed: %w", err)
	}
	return err
}

func maintenanceStatus(ctx context.Context, store *db.DB, directory string, stdout io.Writer) error {
	var out strings.Builder
	file, err := maintenance.ReadFile(directory)
	switch {
	case err != nil:
		fmt.Fprintf(&out, "This machine is in maintenance: it has a maintenance file, or a state directory, that cannot be read (%v).\n", err)
	case file != nil:
		fmt.Fprintf(&out, "This machine is in maintenance by its own file since %s. End it here with: paperboat-server maintenance off\n", file.Since.Format(time.RFC3339))
	}
	status, err := maintenance.ReadStatus(ctx, store)
	switch {
	case err != nil:
		fmt.Fprintf(&out, "The switch for every server could not be read: %v\n", err)
	case status.On:
		fmt.Fprintf(&out, "Maintenance is on since %s, switched on by %s.\n", status.Since.Format(time.RFC3339), status.By)
		if message := (sharedmaintenance.Notice{Text: status.Text, ExpectedEnd: status.ExpectedEnd}).Message(time.Now().UTC()); message != "" {
			fmt.Fprintf(&out, "People read: %s\n", message)
		}
	default:
		fmt.Fprintln(&out, "Maintenance is off.")
	}
	if err == nil && status.Servers > 0 {
		fmt.Fprintf(&out, "%d of %d servers refuse requests.\n", status.ServersOn, status.Servers)
	}
	if len(status.ServersOnFiles) > 0 {
		fmt.Fprintf(&out, "By their own file: %s. End it on each of them.\n", strings.Join(status.ServersOnFiles, ", "))
	}
	_, printErr := io.WriteString(stdout, out.String())
	return errors.Join(err, printErr)
}
