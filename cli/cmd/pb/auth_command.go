package main

import (
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// authLoginCommand declares `pb login`, the browser sign-in.
func authLoginCommand() *cobra.Command {
	login := &cobra.Command{Use: "login", Short: "Add this computer to your account, or sign in again, through browser approval", Args: commandArgs(cobra.NoArgs), RunE: actionRun(authBrowserLogin)}
	login.Flags().Bool("no-browser", false, "print the approval link without opening a browser")
	login.Flags().Bool("reauth", false, "authenticate the current account again")
	login.Flags().Bool("change-account", false, "sign in with another account after browser approval")
	login.Flags().String("name", "", "machine name for this computer when login adds it")
	login.Flags().Uint("ssh-port", 0, "port of the SSH server already running here, when login adds this computer (Linux, macOS)")
	login.Flags().Bool("json", false, "print approval and sign-in states as JSON")
	login.Flags().Bool("fresh", false, "remove this computer's setup and machine record, then add it again")
	login.Flags().String("api-token", "", "sign in with this API token instead of browser approval (- reads it from stdin; or set PAPERBOAT_API_TOKEN)")
	return login
}

// authCobraCommand declares `pb auth`: sign-in state. Signing in, out and switching are pb login, logout and switch.
func authCobraCommand() *cobra.Command {
	auth := &cobra.Command{Use: "auth", Short: "Show and manage the signed-in account", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return command.Help()
		}
		return actionHomeAccount(command)
	}}
	status := &cobra.Command{Use: "status", Short: "Show the active Paperboat account", Args: commandArgs(cobra.NoArgs), RunE: actionRun(authStatus)}
	status.Flags().Bool("json", false, "print JSON")
	auth.AddCommand(status)
	return auth
}
