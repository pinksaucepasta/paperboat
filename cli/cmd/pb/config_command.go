package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// configCobraCommand declares `pb config` with its built-in and feature subcommands.
func configCobraCommand() *cobra.Command {
	group := &cobra.Command{Use: "config", Short: "Change settings, shortcuts and config sync", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return command.Help()
		}
		return actionHomeSettings(command)
	}}
	for _, child := range []struct {
		use, short string
		args       cobra.PositionalArgs
		run        command.Action
		flags      func(*cobra.Command)
	}{
		{"status [machine]", "Show configuration synchronization status", cobra.MaximumNArgs(1), configStatus, func(c *cobra.Command) { c.Flags().Bool("json", false, "print JSON") }},
		{"unassign <machine>", "Remove a config repository assignment", cobra.ExactArgs(1), configUnassign, func(c *cobra.Command) {
			c.Flags().Bool("json", false, "print JSON")
			addYesFlag(c)
		}},
		{"approve <machine>", "Approve the currently reviewed pull revision", cobra.ExactArgs(1), configApproveRevision, jsonFlag},
		{"set <key> <value>", "Set a local configuration value", cobra.ExactArgs(2), configSet, jsonFlag},
		{"unset <key>", "Put a configuration value back to its default", cobra.ExactArgs(1), configUnset, jsonFlag},
		{"path", "Print the config file path", cobra.NoArgs, configPath, jsonFlag},
		{"show", "Print the effective config", cobra.NoArgs, configShow, jsonFlag},
	} {
		entry := &cobra.Command{Use: child.use, Short: child.short, Args: commandArgs(child.args), RunE: actionRun(child.run)}
		child.flags(entry)
		group.AddCommand(entry)
	}
	group.AddCommand(statusBarConfigCommand(), localAccessConfigCommand(), configConflictCobraCommand(), configForceCobraCommand(), customizationCommand(), configRepositoryCobraCommand(), configSyncCobraCommand())
	return group
}

// jsonFlag registers the unlabeled --json flag of the older config commands.
func jsonFlag(command *cobra.Command) { command.Flags().Bool("json", false, "print JSON") }

// configKeys are the keys of pb config set and unset; pb config show prints each.
const configKeys = "server, ssh-target-port, telemetry, agent-skill and route"

func configSet(c *command.Context) error {
	if c.Args().Len() != 2 {
		return localArgumentError("usage: pb config set <key> <value>; the keys are " + configKeys)
	}
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return err
	}
	return writeConfigValue(c, cfg, c.Args().First(), c.Args().Get(1), "updated")
}

func configUnset(c *command.Context) error {
	if c.Args().Len() != 1 {
		return localArgumentError("usage: pb config unset <key>; the keys are " + configKeys)
	}
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return err
	}
	key := c.Args().First()
	defaults := map[string]string{"server": "", "ssh-target-port": strconv.Itoa(int(usermode.SSHPort())), "telemetry": "default", "agent-skill": "on", "route": "default"}
	value, known := defaults[key]
	if !known {
		return localArgumentError("usage: pb config unset <key>; the keys are " + configKeys)
	}
	return writeConfigValue(c, cfg, key, value, "unset")
}

// writeConfigValue saves one key and tells whatever runs from it. did is "updated" or "unset" (an empty server).
func writeConfigValue(c *command.Context, cfg *config.Config, key, value, did string) error {
	switch key {
	case "server":
		if value == "" && did == "unset" {
			cfg.ServerURL = ""
			break
		}
		server, err := config.NormalizeServerURL(value)
		if err != nil {
			return usageError{err: err, publicMessage: "The server URL is invalid. Use an absolute HTTP or HTTPS URL without credentials, a query or a fragment."}
		}
		cfg.SetServer(server)
	case "ssh-target-port":
		port, parseErr := strconv.ParseUint(value, 10, 16)
		if parseErr != nil || port == 0 {
			return localArgumentError("ssh-target-port must be between 1 and 65535")
		}
		return configSetSSHTargetPort(c, uint16(port))
	case "telemetry":
		if err := configSetTelemetry(cfg, value); err != nil {
			return err
		}
	case "agent-skill":
		if value != "on" && value != "off" {
			return localArgumentError("agent-skill must be on or off")
		}
		cfg.AgentSkill = map[string]string{"off": "off"}[value]
	case "route":
		if err := configSetRoute(cfg, value); err != nil {
			return err
		}
	default:
		return localArgumentError("usage: pb config set <key> <value>; the keys are " + configKeys)
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	switch key {
	case "telemetry":
		notifyDaemonTelemetry(c.Context)
	case "agent-skill": // saved first: if the files cannot be changed now, the service does it at its next start
		if _, _, err := syncAgentSkill(cfg); err != nil {
			return fmt.Errorf("the setting is saved, but the skill's files could not be changed: %w", err)
		}
	case "route":
		if err := tellServiceRoute(c.Context, cfg.Route); err != nil {
			return err
		}
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"path": cfg.Path(), "key": key, did: true})
	}
	fmt.Fprintln(c.Writer, cfg.Path())
	return nil
}

func configPath(c *command.Context) error {
	d, err := buildDeps(c)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"path": d.cfg.Path()})
	}
	fmt.Fprintln(c.Writer, d.cfg.Path())
	return nil
}

// configShow prints every key of pb config set under its set name; the other lines say where they are set.
func configShow(c *command.Context) error {
	d, err := buildDeps(c)
	if err != nil {
		return err
	}
	sshPort, sshPortSet := configuredSSHTargetPort()
	telemetry := cmp.Or(d.cfg.Diagnostics.Telemetry, "default")
	if c.Bool("json") {
		shown := map[string]any{"path": d.cfg.Path(), "server": d.cfg.ServerURL, "auth_file_fallback": d.cfg.Auth.AllowFileFallback, "file_paste": d.cfg.FilePaste, "status_bar": d.cfg.StatusBar, "telemetry": telemetry, "agent-skill": cmp.Or(d.cfg.AgentSkill, "on"), "route": cmp.Or(d.cfg.Route, "default")}
		if sshPortSet {
			shown["ssh-target-port"] = sshPort
		}
		return json.NewEncoder(c.Writer).Encode(shown)
	}
	fmt.Fprintf(c.Writer, "server: %s\n", orNone(d.cfg.ServerURL))
	if sshPortSet {
		fmt.Fprintf(c.Writer, "ssh-target-port: %d\n", sshPort)
	}
	fmt.Fprintf(c.Writer, "telemetry: %s\n", telemetry)
	fmt.Fprintf(c.Writer, "agent-skill: %s\n", cmp.Or(d.cfg.AgentSkill, "on"))
	fmt.Fprintf(c.Writer, "route: %s\n", cmp.Or(d.cfg.Route, "default"))
	fmt.Fprintf(c.Writer, "auth.file_fallback: %t (set in the pb config menu)\n", d.cfg.Auth.AllowFileFallback)
	fmt.Fprintf(c.Writer, "file_paste.max_queued_input_bytes: %d (set in the config file)\n", d.cfg.FilePaste.MaxQueuedInputBytes)
	fmt.Fprintf(c.Writer, "status_bar.mode: %s (set with pb config status-bar set)\n", d.cfg.StatusBar.Mode)
	fmt.Fprintf(c.Writer, "status_bar.fullscreen: %s (set with pb config status-bar set)\n", d.cfg.StatusBar.Fullscreen)
	fmt.Fprintf(c.Writer, "status_bar.theme: %s (set with pb config status-bar set)\n", d.cfg.StatusBar.Theme)
	fmt.Fprintf(c.Writer, "local_access.domain: %s (a workspace sets its own with pb domain add --for private)\n", orNone(cmp.Or(namesHere(c.Context).ShownDomain(), localAccessDomain(c.Context))))
	return nil
}
