package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// flagSource reads a command's parsed flags without naming the parser. The
// command logic was written against flag.FlagSet's Lookup and Visit; this is
// the same surface over Cobra's flags, so the logic does not change its mind.
type flagSource interface {
	flagValue(name string) string
	flagChanged(name string) bool
	visitChanged(fn func(name, value string))
}

// cmdFlags is the flagSource of the command being run.
type cmdFlags struct{ cmd *cobra.Command }

func (c cmdFlags) lookup(name string) *pflag.Flag {
	if f := c.cmd.Flags().Lookup(name); f != nil {
		return f
	}
	if f := c.cmd.InheritedFlags().Lookup(name); f != nil {
		return f
	}
	return c.cmd.PersistentFlags().Lookup(name)
}

func (c cmdFlags) flagValue(name string) string {
	if f := c.lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}

func (c cmdFlags) flagChanged(name string) bool {
	f := c.lookup(name)
	return f != nil && f.Changed
}

func (c cmdFlags) visitChanged(fn func(name, value string)) {
	c.cmd.NonInheritedFlags().VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			fn(f.Name, f.Value.String())
		}
	})
}

// valuesFlags is the flagSource of an internal call (no command line): a flag
// present in the map is set, with that value.
type valuesFlags map[string]string

func (v valuesFlags) flagValue(name string) string { return v[name] }

func (v valuesFlags) flagChanged(name string) bool { _, ok := v[name]; return ok }

func (v valuesFlags) visitChanged(fn func(name, value string)) {
	names := make([]string, 0, len(v))
	for name := range v {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fn(name, v[name])
	}
}

// emptyFlags is the flagSource of a call with no flags at all: every value is
// its zero value, and the logic's defaults apply.
var emptyFlags valuesFlags

// invocationArgs is the command line execute() was asked to run, after the
// global --debug and --no-telemetry were taken out (elevated puts them back).
// A command that re-runs itself with sudo passes it on unchanged, so the
// elevated run sees exactly what the operator typed.
var invocationArgs []string

func elevatedHere(ctx context.Context, out io.Writer) error {
	return elevated(ctx, invocationArgs, out)
}

// newRootCommand is pbh's command tree, built the way pb builds its own:
// Short, Long and Example on every command, groups for the root list, and
// silence on errors, which execute() prints and codes in one place.
func newRootCommand(observe func(context.Context, string, error)) *cobra.Command {
	root := &cobra.Command{
		Use:   "pbh",
		Short: "Install and manage your own Paperboat on this host",
		Long: `Installs and manages your own Paperboat on this host: this machine can run
your own Paperboat (the parts in /etc/paperboat/paperboat.env), be a node of
one, or hold its database.

Parts: ` + strings.Join(everyPart, ", ") + ` (the database when pbh runs it).

Add --debug to any command to also print its structured diagnostic records.
pbh reports its own errors to Paperboat. Add --no-telemetry to a command to
send it none; setup, install and restore keep that as PAPERBOAT_TELEMETRY=off
in /etc/paperboat/paperboat.env. For the first admin, or an admin who is
locked out, ` + "`pbh admin link`" + ` prints a one-time link into the admin panel.`,
		Example: `  pbh setup             ask what to set up here
  pbh apply --check     say whether the settings are good, changing nothing
  pbh doctor            check the parts on this machine
  pbh logs --follow relay`,
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       versionLine(),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usage("unknown command; run pbh help")
			}
			if !isTerminal(os.Stdin) {
				return usage("without a terminal, name a command: pbh install, pbh apply, pbh admin link, pbh status, pbh doctor, pbh logs or pbh restart [" + partWords + "], or pbh uninstall (pbh help lists every command)")
			}
			return setupRun(cmd.Context(), "", cmd.OutOrStdout())
		},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.PersistentFlags().Bool("debug", false, "also print structured diagnostic records")
	root.PersistentFlags().Bool("no-telemetry", false, "send no error reports to Paperboat")
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if f := cmd.Flags().Lookup("debug"); f != nil && f.Changed {
			debug = true
		}
		if f := cmd.Flags().Lookup("no-telemetry"); f != nil && f.Changed {
			noTelemetry = true
		}
		return nil
	}
	for _, group := range []struct{ id, title string }{
		{"set-up", "Set up this machine:"},
		{"run", "Run and update it:"},
		{"remove", "Remove it:"},
		{"about", "About pbh:"},
	} {
		root.AddGroup(&cobra.Group{ID: group.id, Title: group.title})
	}
	root.SetHelpCommandGroupID("about")
	root.SetCompletionCommandGroupID("about")

	setup := setupCommandC()
	setup.GroupID = "set-up"
	install := installCommandC()
	install.GroupID = "set-up"
	apply := applyCommandC()
	apply.GroupID = "set-up"
	restore := restoreCommandC()
	restore.GroupID = "set-up"
	admin := adminCommandC()
	admin.GroupID = "set-up"
	checkHost := checkHostCommandC()
	checkHost.GroupID = "set-up"

	serve := serveCommandC(observe)
	serve.GroupID = "run"
	status := statusCommandC()
	status.GroupID = "run"
	logs := logsCommandC()
	logs.GroupID = "run"
	journal := journalCommandC()
	journal.GroupID = "run"
	restart := restartCommandC()
	restart.GroupID = "run"
	update := updateCommandC()
	update.GroupID = "run"
	updateApply := updateApplyCommandC()
	updateApply.GroupID = "run"
	maintenance := maintenanceCommandC()
	maintenance.GroupID = "run"
	doctor := doctorCommandC()
	doctor.GroupID = "run"

	uninstall := uninstallCommandC()
	uninstall.GroupID = "remove"

	versionCmd := versionCommandC()
	versionCmd.GroupID = "about"

	root.AddCommand(setup, install, apply, restore, admin, checkHost,
		serve, status, logs, journal, restart, update, updateApply, maintenance, doctor,
		uninstall, versionCmd, databaseCommandC(), updateTaskCommandC(), updateSettleCommandC())
	root.InitDefaultCompletionCmd()
	for _, child := range root.Commands() {
		if child.Name() == "completion" {
			child.Long = "Generate the autocompletion script for bash, fish, powershell or zsh and print it to standard output. Follow the selected subcommand's installation instructions; generating a script does not modify your shell configuration."
		}
	}
	return root
}

// noArgsUsage is cobra.NoArgs with pbh's own sentence for the mistake.
func noArgsUsage(message string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != 0 {
			return usage(message)
		}
		return nil
	}
}

func serveCommandC(observe func(context.Context, string, error)) *cobra.Command {
	command := &cobra.Command{
		Use:   "serve",
		Short: "Run the node in the foreground (the systemd unit runs this)",
		Long: `Run the installed node in the foreground: reapply the host firewall rules, serve the claim API on
the address chosen at install, and supervise the relay and edge containers until SIGINT or
SIGTERM. The paperboat-selfhost systemd unit runs this; run it by hand only to debug.`,
		Args: noArgsUsage("unexpected arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			return serve(cmd.Context(), dir, cmd.OutOrStdout(), observe)
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	return command
}

func statusCommandC() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the paperboat-selfhost service state",
		Long: `Show the paperboat-selfhost service state (systemctl status). A running service is not
readiness; use pbh doctor for the host and the console, Network, for what it runs.`,
		Example: "  pbh status",
		Args:    noArgsUsage("status accepts no arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			command := exec.CommandContext(cmd.Context(), "systemctl", "status", "--no-pager", "paperboat-selfhost.service")
			command.Stdout = cmd.OutOrStdout()
			command.Stderr = cmd.OutOrStdout()
			return command.Run()
		},
	}
}

func checkHostCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "check-host",
		Short: "Check that this operating system and architecture are supported",
		Long: `Check that this operating system and architecture are supported, and with an install command's --api and
join token that this machine can use the command (as root, when it is a node already). Changes nothing.`,
		Example: "  pbh check-host --api https://api.example.test --join-file /root/pb-join-token",
		Args:    noArgsUsage("unexpected check-host arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return checkHost(cmd.Context(), cmdFlags{cmd}, cmd.OutOrStdout())
		},
	}
	addJoinFlagsC(command)
	command.Flags().String("control-ca", "", "CA certificate file for a private control plane (default: public roots)")
	return command
}

func versionCommandC() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the pbh version",
		Long: `Print the pbh version and, in a release build, the source commit it was built from. The release
installer and pbh update report this same line, so an operator can tell which build is running
here before updating it.`,
		Example: "  pbh version",
		Args:    noArgsUsage("unexpected version arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), versionLine())
			return nil
		},
	}
}

// databaseCommandC is the cron entry point (database.RunScheduled joins its
// words itself), so help does not list it and its arguments pass untouched.
func databaseCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:                "database",
		Short:              "Run a scheduled database backup step",
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return database.RunScheduled(cmd.Context(), cmd.OutOrStdout(), version, args)
		},
	}
	return command
}

// checkHost is `pbh check-host` once its flags are read.
func checkHost(ctx context.Context, src flagSource, out io.Writer) error {
	if _, err := lineProxy(src.flagValue("proxy-file")); err != nil {
		return err
	}
	if err := containers.CheckHost(); err != nil {
		return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
	}
	fmt.Fprintln(out, "This machine is supported.")
	if err := notWithdrawn(ctx, out); err != nil {
		return err
	}
	api, token, err := joinLine(src)
	if err != nil {
		return err
	}
	if strings.HasPrefix(token, containers.MainCodePrefix) {
		parts, err := containers.CodeParts(ctx, api, src.flagValue("control-ca"), token)
		if err != nil {
			return joinError(err)
		}
		return runnable(parts)
	}
	joiner, err := joinerFromFlags(src)
	if err != nil || joiner == nil {
		return err
	}
	return checkJoin(ctx, joiner, defaultState)
}

// normalizeArgs rewrites a single-dash long flag (-lines) to the double-dash
// spelling Cobra takes. The stdlib flag package pbh used accepted both, and
// callers (the install line, unit files, scripts) may use either; shorthand
// clusters are not rewritten. Arguments after -- pass through untouched.
func normalizeArgs(root *cobra.Command, args []string) []string {
	known := map[string]bool{"help": true}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		for _, set := range []*pflag.FlagSet{c.Flags(), c.PersistentFlags(), c.InheritedFlags()} {
			set.VisitAll(func(f *pflag.Flag) { known[f.Name] = true })
		}
		for _, child := range c.Commands() {
			walk(child)
		}
	}
	walk(root)
	out := make([]string, len(args))
	for i, arg := range args {
		switch {
		case arg == "--":
			copy(out[i:], args[i:])
			return out
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 2:
			name, _, _ := strings.Cut(arg[1:], "=")
			if known[name] {
				out[i] = "--" + arg[1:]
				continue
			}
			out[i] = arg
		default:
			out[i] = arg
		}
	}
	return out
}

// runTree executes the tree and turns Cobra's flag and lookup errors into the
// one-line usage errors pbh has always printed. Logic errors pass through.
func runTree(ctx context.Context, args []string, out io.Writer, observe func(context.Context, string, error)) error {
	invocationArgs = args
	root := newRootCommand(observe)
	root.SetOut(out)
	root.SetErr(io.Discard)
	root.SetArgs(normalizeArgs(root, args))
	_, err := root.ExecuteContextC(ctx)
	if err == nil {
		return nil
	}
	if mapped, ok := usageMessage(root, args, err); ok {
		return mapped
	}
	return err
}

func usageMessage(root *cobra.Command, args []string, err error) (error, bool) {
	var mistyped usageError
	var owned commandError
	if errors.As(err, &mistyped) || errors.As(err, &owned) {
		return err, false
	}
	path := commandPathOf(root, args)
	message := firstLine(err.Error())
	switch {
	case strings.HasPrefix(message, "unknown flag: "):
		message = "unknown flag " + strings.TrimPrefix(message, "unknown flag: ")
	case strings.HasPrefix(message, "unknown shorthand flag:"):
		// pflag's wording stands.
	case strings.HasPrefix(message, "unknown command"):
		if path == "admin" {
			return usage("use pbh admin link or pbh admin machine"), true
		}
		if path == "" {
			return usage("unknown command; run pbh help"), true
		}
		return usage(fmt.Sprintf("%s: unknown command; run pbh %s --help", path, path)), true
	case strings.HasPrefix(message, "invalid argument"), strings.HasPrefix(message, "flag needs an argument"), strings.HasPrefix(message, "unknown flag"):
		// wording stands
	default:
		return err, false
	}
	if path == "" {
		return usage(message + "; run pbh help"), true
	}
	return usage(fmt.Sprintf("%s: %s; run pbh %s --help", path, message, path)), true
}

func firstLine(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return text[:i]
	}
	return text
}

// commandPathOf walks the words of args that name subcommands and returns
// their path without the leading "pbh", or "" at the root.
func commandPathOf(root *cobra.Command, args []string) string {
	current := root
	var path []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			break
		}
		var next *cobra.Command
		for _, child := range current.Commands() {
			if child.Name() == arg {
				next = child
				break
			}
		}
		if next == nil {
			break
		}
		path = append(path, arg)
		current = next
	}
	return strings.Join(path, " ")
}
