package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/spf13/cobra"
)

const maxLogLines = 10000

// everyPart is each thing pbh runs on a machine, the one list logs, restart, journal, doctor and help know: each
// container, and the database when pbh runs it.
var everyPart = append(slices.Clone(containers.Components), databasePart)

const databasePart = string(installation.Database)

var partWords = strings.Join(everyPart, "|")

// componentContainers are the containers of the parts in dir that component names (all of them when empty), keyed by
// the part's name. The database runs outside Docker: its container is "".
func componentContainers(dir, component string) (map[string]string, error) {
	server, node, db := containers.ServerInstalled(dir) || containers.PagesInstalled(dir), nodeInstalled(dir), databaseIsOurs()
	switch {
	case component == databasePart && !db:
		return nil, commandError("pbh runs no database on this machine")
	case component == databasePart:
		return map[string]string{databasePart: ""}, nil
	case component == "":
	case node && (!server || component == "relay" || component == "edge"), !server && !db:
		return nodeComponentContainers(dir, component)
	case server:
		return serverComponentContainers(dir, component)
	default:
		return nil, commandError("this machine does not run the " + component + "; it runs the database")
	}
	found := map[string]string{}
	if db {
		found[databasePart] = ""
	}
	if server {
		more, err := serverComponentContainers(dir, "")
		if err != nil {
			return nil, err
		}
		maps.Copy(found, more)
	}
	if !node && (server || db) {
		return found, nil
	}
	if server || db {
		if running, err := selfhost.ComponentDirectories(dir); err != nil || len(running) == 0 {
			return found, err // the relay and the edge are both turned off
		}
	}
	more, err := nodeComponentContainers(dir, "")
	if err != nil {
		return nil, err
	}
	maps.Copy(found, more)
	return found, nil
}

func nodeComponentContainers(dir, component string) (map[string]string, error) {
	config, err := selfhost.ReadConfig(dir)
	if err != nil {
		return nil, withMessage("could not read the installation; run the self-host installer first, or pass --state-dir", err)
	}
	found := map[string]string{}
	running, err := selfhost.ComponentDirectories(dir)
	if err != nil {
		return nil, err
	}
	for _, c := range config.Components {
		name := c.Capability
		if component == "" && !slices.Contains(running, filepath.Join(dir, c.Capability)) {
			continue // turned off in the console
		}
		if name == "tunnel" {
			name = "edge"
		}
		if component == "" || component == name {
			found[name] = containers.ContainerName(dir, c.Capability)
		}
	}
	if len(found) == 0 && component == "" {
		return nil, commandError("this node runs neither the relay nor the edge: both are turned off in the console")
	}
	if len(found) == 0 {
		return nil, commandError("this node does not run the " + component + "; it runs " + map[string]string{"relay": "the relay", "tunnel": "the edge", "both": "the relay and the edge"}[installationMode(config)])
	}
	return found, nil
}

func serverComponentContainers(dir, component string) (map[string]string, error) {
	c, err := containers.LoadProxyConfig(dir)
	if err != nil {
		return nil, withMessage("could not read the server installation; run pbh apply", err)
	}
	found := map[string]string{}
	roles := []string{"server", "proxy"}
	if c.PagesOnly {
		roles = roles[1:]
	}
	if c.Images.Console != "" {
		roles = append(roles, "console")
	}
	if c.Images.Admin != "" {
		roles = append(roles, "admin")
	}
	if c.Storage {
		roles = append(roles, "storage")
	}
	if c.Tracker != "" {
		roles = append(roles, "tracker")
	}
	for _, role := range roles {
		if component == "" || component == role {
			found[role] = containers.ServerContainer(dir, role)
		}
	}
	if len(found) == 0 {
		return nil, commandError("this machine does not run the " + component + " (it runs " + strings.Join(roles, ", ") + ")")
	}
	return found, nil
}

// withMessage keeps err for typed consumers and our error report but shows the operator only message, and the messages pbh
// wrote itself inside err (ownWords): so every failure of these commands names the step and what to do.
func withMessage(message string, err error) error {
	return fmt.Errorf("%w: %w", commandError(message), err)
}

// requireContainer fails with what to do when the component's container does not exist: an unclaimed node
// runs only its claim server, and the relay and edge start after it is claimed.
func requireContainer(ctx context.Context, component, container string) error {
	if component == databasePart {
		return nil // no container
	}
	if err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.Id}}", container).Run(); err != nil {
		hint := "run pbh doctor"
		if component == "relay" || component == "edge" {
			hint = "add this node in the console (Network, your region, Add node) or the admin panel (Regions, the region, Add node) first"
		}
		return withMessage("the "+component+" is not running yet: "+hint, err)
	}
	return nil
}

func journalCommandC() *cobra.Command {
	return &cobra.Command{
		Use:   "journal [part]",
		Short: "Size the host journal that keeps the logs (install runs it too)",
		Long: `Size the host journal that keeps the containers' logs, the way pbh install and update do: logs are capped by
size only (the oldest lines go first, with no age limit) and the journal never takes its disk below a free-space
floor. PAPERBOAT_LOG_MAX_SIZE (default 32G) sets the cap and PAPERBOAT_LOG_KEEP_FREE (default 10G, at most a
fifth of the disk) the floor, both in the settings file; a value set once is kept. Logs survive every container
recreate: read them with journalctl -t paperboat-edge (or -server, and so on). Named a container part
(server|console|admin|proxy|storage|tracker|relay|edge), it also prints that container's Docker logging as JSON; the
database is not accepted because it keeps its own log file. Needs root (it re-runs itself with sudo).`,
		Example: "  pbh journal edge",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 || len(args) == 1 && !slices.Contains(everyPart, args[0]) {
				return usage("use pbh journal [" + strings.Join(slices.DeleteFunc(slices.Clone(everyPart), func(part string) bool { return part == databasePart }), "|") + "]")
			}
			if len(args) == 1 && args[0] == databasePart {
				return usage("the database keeps its log in a file, not in the journal: read it with pbh logs database")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			component := ""
			if len(args) == 1 {
				component = args[0]
			}
			return journalCommand(cmd.Context(), component, cmd.OutOrStdout())
		},
	}
}

// journalCommand is `pbh journal`: the log setup pbh install runs, on its own. Named a component, it prints that
// container's Docker logging as JSON on out, and its report goes to stderr.
func journalCommand(ctx context.Context, component string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return elevatedHere(ctx, out)
	}
	report := out
	if component != "" {
		report = os.Stderr
	}
	journald, err := containers.SetupJournal(ctx, pbhSetting, report)
	if err != nil {
		return commandError("the log size setting is invalid: " + err.Error() + "; fix it in the settings file and rerun pbh journal")
	}
	if component != "" {
		return json.NewEncoder(out).Encode(containers.ContainerLogging(journald, component))
	}
	return nil
}

func logsCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "logs [part]",
		Short: "Show the logs of the parts here, or of one (--follow, --since, --lines)",
		Long: `Show the logs of the parts on this machine. Name one (` + partWords + `), or none
for all of them, each line marked with its part. --lines (default 200, at most 10000) bounds what is read and --since
(for example 10m) the containers' lines; the database's log is a file, so only --lines bounds it. --follow keeps
streaming until interrupted. Needs root (it re-runs itself with sudo).`,
		Example: `  pbh logs --since 1h server
  pbh logs --follow relay`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usage("name at most one part: " + partWords)
			}
			if len(args) == 1 && !slices.Contains(everyPart, args[0]) {
				return usage("unexpected logs arguments; use pbh logs [--follow] [" + partWords + "]")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			component := ""
			if len(args) == 1 {
				component = args[0]
			}
			follow, _ := cmd.Flags().GetBool("follow")
			since, _ := cmd.Flags().GetDuration("since")
			lines, _ := cmd.Flags().GetInt("lines")
			dir, _ := cmd.Flags().GetString("state-dir")
			return logsCommand(cmd.Context(), component, logsOptions{dir: dir, follow: follow, since: since, lines: lines}, cmd.OutOrStdout())
		},
	}
	command.Flags().Bool("follow", false, "keep streaming new lines until interrupted")
	command.Flags().Duration("since", 0, "only lines newer than this, for example 10m or 2h")
	command.Flags().Int("lines", 200, "most recent lines to show per component (at most "+strconv.Itoa(maxLogLines)+")")
	command.Flags().String("state-dir", defaultState, "installation state directory")
	return command
}

type logsOptions struct {
	dir    string
	follow bool
	since  time.Duration
	lines  int
}

// logsCommand is `pbh logs`: docker logs of each part's container, bounded by --lines and --since, and the end of the
// database's log file.
func logsCommand(ctx context.Context, component string, o logsOptions, out io.Writer) error {
	follow, since, lines, dir := o.follow, o.since, o.lines, o.dir
	if dir == "" {
		dir = defaultState
	}
	if lines < 1 || lines > maxLogLines || since < 0 {
		return usage("--lines must be 1 to " + strconv.Itoa(maxLogLines) + " and --since must not be negative")
	}
	if os.Geteuid() != 0 && dir == defaultState {
		return elevatedHere(ctx, out)
	}
	targets, err := componentContainers(dir, component)
	if err != nil {
		return err
	}
	dockerArgs := []string{"logs", "--tail", strconv.Itoa(lines)}
	if since > 0 {
		dockerArgs = append(dockerArgs, "--since", since.String())
	}
	if follow {
		dockerArgs = append(dockerArgs, "--follow")
	}
	for name, container := range targets {
		if err := requireContainer(ctx, name, container); err != nil {
			return err
		}
	}
	var lock sync.Mutex
	var group sync.WaitGroup
	failures := make(chan error, len(targets))
	for name, container := range targets {
		prefix := ""
		if len(targets) > 1 {
			prefix = name + " | "
		}
		cmd := exec.CommandContext(ctx, "docker", append(append([]string{}, dockerArgs...), container)...)
		if name == databasePart { // a plain file: --lines bounds it, --since cannot
			tail := []string{"-n", strconv.Itoa(lines), database.LogFile}
			if follow {
				tail = append([]string{"-F"}, tail...)
			}
			cmd = exec.CommandContext(ctx, "tail", tail...)
		}
		writer := &prefixWriter{out: out, prefix: prefix, lock: &lock}
		cmd.Stdout, cmd.Stderr = writer, writer // docker logs replays the container's stderr on its own stderr
		group.Add(1)
		go func() {
			defer group.Done()
			if err := cmd.Run(); err != nil && ctx.Err() == nil {
				failures <- withMessage("could not read the "+name+" logs; run pbh status", err)
			}
			writer.flush()
		}()
	}
	group.Wait()
	close(failures)
	return errors.Join(drain(failures)...)
}

func drain(c chan error) (errs []error) {
	for err := range c {
		errs = append(errs, err)
	}
	return errs
}

// prefixWriter writes whole lines, each starting with prefix; one lock keeps lines of two containers apart.
type prefixWriter struct {
	out    io.Writer
	prefix string
	lock   *sync.Mutex
	buf    []byte
}

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.emit(w.buf[:i+1])
		w.buf = w.buf[i+1:]
	}
}

func (w *prefixWriter) flush() {
	if len(w.buf) > 0 {
		w.emit(append(w.buf, '\n'))
		w.buf = nil
	}
}

func (w *prefixWriter) emit(line []byte) {
	w.lock.Lock()
	defer w.lock.Unlock()
	fmt.Fprint(w.out, w.prefix+string(line))
}

// restartCommandC is `pbh restart`: the whole service, or one component. A stopped component container is brought
// back by the service itself (it waits for the node to be ready again), so restart waits for that.
func restartCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "restart [part]",
		Short: "Restart the service, or only one part",
		Long: `Restart the paperboat-selfhost service, or only one part when named (` + partWords + `);
restart waits until a named container runs. Needs root (it re-runs itself with sudo).`,
		Example: `  pbh restart
  pbh restart edge`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usage("name at most one part: " + partWords)
			}
			if len(args) == 1 && !slices.Contains(everyPart, args[0]) {
				return usage("unexpected restart arguments; use pbh restart [" + partWords + "]")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			component := ""
			if len(args) == 1 {
				component = args[0]
			}
			dir, _ := cmd.Flags().GetString("state-dir")
			return restartCommand(cmd.Context(), component, dir, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	return command
}

func restartCommand(ctx context.Context, component, dir string, out io.Writer) error {
	if dir == "" {
		dir = defaultState
	}
	if os.Geteuid() != 0 && dir == defaultState {
		return elevatedHere(ctx, out)
	}
	if component == "" {
		if _, err := exec.CommandContext(ctx, "systemctl", "restart", "paperboat-selfhost.service").Output(); err != nil {
			return withMessage("could not restart the service; run pbh status", err)
		}
		fmt.Fprintln(out, "Restarted paperboat-selfhost.service. Run pbh status to check it.")
		return nil
	}
	targets, err := componentContainers(dir, component)
	if err != nil {
		return err
	}
	if component == databasePart {
		if err := database.Restart(ctx); err != nil {
			return withMessage("could not restart the database; run pbh logs database", err)
		}
		fmt.Fprintln(out, "Restarted the database.")
		return nil
	}
	container := targets[component]
	if err := requireContainer(ctx, component, container); err != nil {
		return err
	}
	verb := "stop" // the service starts it again
	if component == "console" || component == "admin" {
		verb = "restart" // Docker keeps these two running
	}
	if _, err := exec.CommandContext(ctx, "docker", verb, container).Output(); err != nil {
		return withMessage("could not restart the "+component+"; run pbh logs "+component, err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if output, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}}", container).Output(); err == nil && strings.TrimSpace(string(output)) == "true" {
			fmt.Fprintf(out, "Restarted the %s.\n", component)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return commandError("the " + component + " did not come back within 2 minutes; run pbh logs " + component)
}
