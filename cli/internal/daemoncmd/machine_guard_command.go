package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/spf13/cobra"
	"os"
	"strings"
)

// Tests replace it so install never reads the host's real guard socket.
var machineGuardBrowserDomain = hostinstall.MachineGuardBrowserDomain

func AddMachineGuardCommand(root *cobra.Command) {
	command := &cobra.Command{Use: "machine-guard", Short: "Manage protected local machine access"}
	run := &cobra.Command{Use: "run", Short: "Run the machine guard under service supervision", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg := machineguard.Config{TCPListeners: machineservices.GuardLister()}
		if container, _ := cmd.Flags().GetBool("container"); container {
			// Only pb daemon --foreground passes this (hostruntimecmd): the guard of a container with no
			// service manager, which records the server's local access domain as pb install would.
			controlURL, _ := cmd.Flags().GetString("control-url")
			// A restart reuses the recorded domain: no network call before the socket opens.
			domain, err := machineguard.RecordedDefaultBrowserDomain()
			if err != nil || domain == "" {
				domain, err = machineGuardBrowserDomain(cmd.Context(), controlURL)
			}
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "machine guard stopped: local access domain:", err)
				return err
			}
			cfg.Container, cfg.BrowserDomain = true, domain
		}
		err := machineguard.Serve(cmd.Context(), cfg)
		if err != nil {
			// The service log is the only place a stopped guard can say why; pb's error printer hides untyped errors.
			fmt.Fprintln(cmd.ErrOrStderr(), "machine guard stopped:", err)
		}
		return err
	}}
	install := &cobra.Command{Use: "install", Short: "Install the root-owned machine guard service", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		domain, _ := cmd.Flags().GetString("browser-domain")
		if strings.TrimSpace(domain) == "" {
			cfg, err := loadDaemonConfig(cmd)
			if err != nil {
				return err
			}
			domain, err = machineGuardBrowserDomain(cmd.Context(), cfg.ServerURL)
			if err != nil {
				return err
			}
		}
		undo, err := machineguard.Install(cmd.Context(), executable, domain, nil)
		if err != nil {
			return err
		}
		undo.Discard()
		return writeDaemonCommandResult(cmd, map[string]any{"installed": true}, "Machine guard installed.")
	}}
	run.Flags().Bool("container", false, "container mode, set by pb daemon --foreground")
	run.Flags().String("control-url", "", "Paperboat server URL (container mode)")
	_ = run.Flags().MarkHidden("container")
	_ = run.Flags().MarkHidden("control-url")
	install.Flags().Bool("json", false, "print JSON")
	install.Flags().String("browser-domain", "", "local access domain of the Paperboat server (kept when already recorded)")
	uninstall := newMachineGuardUninstallCommand(machineguard.Uninstall)
	command.AddCommand(run, install, uninstall)
	addMachineGuardPlatformCommands(command)
	root.AddCommand(command)
}

func newMachineGuardUninstallCommand(remove func(context.Context) (machineguard.UninstallResult, error)) *cobra.Command {
	command := &cobra.Command{Use: "uninstall", Short: "Remove machine access while retaining cached-address protection", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		result, err := remove(cmd.Context())
		message := "Machine access removed; address protection retained."
		if err == nil && len(result.Removed) == 0 && len(result.Retained) == 0 {
			message = "No machine guard installation found."
		}
		if err != nil {
			message = "Machine access removal incomplete; retry uninstall."
		}
		if len(result.Retained) > 0 {
			message += " Retained: " + strings.Join(result.Retained, "; ") + "."
		}
		jsonOutput, _ := cmd.Flags().GetBool("json")
		var outputErr error
		if err != nil && jsonOutput {
			outputErr = json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				SchemaVersion string                       `json:"schema_version"`
				OK            bool                         `json:"ok"`
				Data          machineguard.UninstallResult `json:"data"`
				Error         string                       `json:"error"`
			}{"1.0", false, result, "Machine access removal incomplete; retry uninstall."})
		} else {
			outputErr = writeDaemonCommandResult(cmd, result, message)
		}
		return errors.Join(err, outputErr)
	}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}
