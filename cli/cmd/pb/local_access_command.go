package main

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/spf13/cobra"
)

type localAccessCommandError struct {
	message string
	cause   error
}

func (e localAccessCommandError) Error() string { return e.message }
func (e localAccessCommandError) Unwrap() error { return e.cause }

func localAccessFailure(message string, cause error) error {
	if cause == nil {
		return nil
	}
	return localAccessCommandError{message: message, cause: cause}
}

func localAccessConfigCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "local-access",
		Short: "Show the domains of private addresses",
		Long:  "Show the domains this computer uses for private addresses such as https://3000.homelab.<domain>. A workspace adds its own with `pb domain add <domain> --for private`; every computer and phone of the workspace then uses it by itself.",
	}
	show := &cobra.Command{Use: "show", Short: "Show the domains of private addresses", Long: "Show the domains this computer uses for private addresses, and whether the workspace's own domain works here. This is a read-only view: it changes nothing.", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error {
		cfg, err := config.Load(configPathFlag(command))
		if err != nil {
			return err
		}
		return writeLocalAccessShow(command, cfg)
	}}
	show.Flags().Bool("json", false, "print JSON")
	command.AddCommand(show)
	return command
}

// machineGuardStatus asks the machine guard, the only owner of the local
// access domains, for its status.
func machineGuardStatus(ctx context.Context) (machineguard.RuntimeStatus, error) {
	guard, err := machineguard.Connect(ctx, machineguard.DefaultSocket())
	if err != nil {
		return machineguard.RuntimeStatus{}, err
	}
	defer guard.Close()
	return guard.Status(ctx)
}

// localAccessDomain is the domain local URLs use for this user; "" means the
// guard is not reachable or records none.
func localAccessDomain(ctx context.Context) string {
	status, err := installDependenciesOf(ctx).guardStatus(ctx)
	if err != nil {
		return ""
	}
	return status.BrowserDomain
}

// privateDomainStates are the guard's words for a private domain, as a person reads them.
var privateDomainStates = map[string]string{
	machineguard.PrivateDomainReady:    "works on this computer",
	machineguard.PrivateDomainChecking: "being checked",
	machineguard.PrivateDomainRefused:  "not used: its DNS records do not lead to this computer, or it is not verified",
	machineguard.PrivateDomainBlocked:  "not used yet: this network blocks the DNS check, which needs https://1.1.1.1 and https://8.8.8.8",
}

func writeLocalAccessShow(command *cobra.Command, cfg *config.Config) error {
	status, err := installDependenciesOf(command.Context()).guardStatus(command.Context())
	if err != nil {
		status = machineguard.RuntimeStatus{}
	}
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
		private := status.PrivateDomains
		if private == nil {
			private = map[string]string{}
		}
		return localAccessFailure("local access settings view could not be written", writeCLIJSON(command.OutOrStdout(), map[string]any{"path": cfg.Path(), "domain": status.BrowserDomain, "private_domains": private}))
	}
	text := ""
	for _, domain := range slices.Sorted(maps.Keys(status.PrivateDomains)) {
		text += fmt.Sprintf("private domain: %s (%s)\n", domain, privateDomainStates[status.PrivateDomains[domain]])
	}
	domain := status.BrowserDomain
	if domain == "" {
		domain = "(not set up; run pb install)"
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "%sdomain: %s\n", text, domain)
	return localAccessFailure("local access settings view could not be written", err)
}
