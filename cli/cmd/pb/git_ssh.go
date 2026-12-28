package main

import (
	"errors"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"
)

// gitSSHCall is what Git asks its ssh program for: [options] [--] [user@]host command (connect.c push_ssh_options and
// fill_ssh_args, Git LFS's ssh/ssh.go). probe is -G, with which Git finds out whether the program speaks OpenSSH's options.
type gitSSHCall struct {
	host    string
	command []string
	port    bool
	probe   bool
}

func parseGitSSH(args []string) gitSSHCall {
	call := gitSSHCall{}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		option := args[0]
		args = args[1:]
		switch {
		case option == "--":
			if len(args) > 0 {
				call.host, call.command = args[0], args[1:]
			}
			return call
		case option == "-G":
			call.probe = true
		case option == "-o" || option == "-p":
			call.port = call.port || option == "-p"
			if len(args) > 0 {
				args = args[1:]
			}
		case strings.HasPrefix(option, "-p"):
			call.port = true
		}
	}
	if len(args) > 0 {
		call.host, call.command = args[0], args[1:]
	}
	return call
}

// actionGitSSH is Git's ssh program on Windows (core.sshCommand, set by pb install). pb itself runs the command on a
// Paperboat machine; every other address, and a machine's address with a port of its own, goes to the ssh Git would use.
func actionGitSSH(cobraCommand *cobra.Command, args []string) error {
	call := parseGitSSH(args)
	if call.probe {
		return nil
	}
	if call.host != "" && len(call.command) > 0 && !call.port {
		_, host, found := strings.Cut(call.host, "@")
		if !found {
			host = call.host
		}
		if names, err := configuredManagedSSHNames(actionContext(cobraCommand, nil)); err == nil {
			if _, ours := names.Cut(host); ours {
				return connectSSH(cobraCommand, append([]string{call.host}, call.command...), 1)
			}
		}
	}
	// user-console: the ssh of the user's own git command.
	ssh := exec.CommandContext(cobraCommand.Context(), "ssh", args...)
	ssh.Stdin, ssh.Stdout, ssh.Stderr = cobraCommand.InOrStdin(), cobraCommand.OutOrStdout(), cobraCommand.ErrOrStderr()
	err := ssh.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exitCodeError{code: exit.ExitCode()}
	}
	return err
}
