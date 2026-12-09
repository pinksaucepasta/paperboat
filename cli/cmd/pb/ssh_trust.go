package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// sshTrustCommand is `pb ssh trust`: on Windows SYSTEM writes PaperboatSshd's CAs and trusts only CA sets signed for
// the account an administrator named (bind-owner). pb pair and recipe pairing name it; this names the owner the server
// gives this machine's CA set, after an administrator saw its email.
func sshTrustCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "trust",
		Short: "Let managed SSH on this Windows computer trust your Paperboat account (administrator)",
		Long: "Let managed SSH on this Windows computer trust the account that owns this machine.\n\n" +
			"On Windows, Paperboat's SSH server trusts only certificate authorities the server signed for one owner account, " +
			"named by an administrator: pb pair and recipe pairing name it. When pb ssh to this machine says to run pb ssh " +
			"trust, run it in an elevated terminal (Run as administrator). It asks the server whose managed SSH this machine " +
			"gets, shows that account's email and asks you to confirm. Outside a terminal pass --yes with that --account id.",
		Args: commandArgs(cobra.NoArgs),
		RunE: actionSSHTrust,
	}
	command.Flags().Bool("yes", false, "trust without asking (needs --account)")
	command.Flags().String("account", "", "the account id --yes must match")
	return command
}

// Test seams.
var (
	sshTrustWindows  = runtime.GOOS == "windows"
	sshTrustElevated = elevation.IsCurrentProcessElevated
	sshTrustAccount  = caSetOwner
)

func actionSSHTrust(command *cobra.Command, _ []string) error {
	if !sshTrustWindows {
		return localArgumentError("pb ssh trust is for Windows: on this system managed SSH needs no administrator step")
	}
	if !sshTrustElevated() {
		return localArgumentError("pb ssh trust needs an elevated terminal: open one with Run as administrator, then run pb ssh trust again")
	}
	ctx, cancel := context.WithTimeout(command.Context(), time.Minute)
	defer cancel()
	owner, err := sshTrustAccount(ctx, command)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	yes, _ := command.Flags().GetBool("yes")
	account, _ := command.Flags().GetString("account")
	switch {
	case yes && strings.TrimSpace(account) != owner.ID:
		return localArgumentError("pb ssh trust --yes needs --account " + owner.ID + " (" + owner.Email + ", the owner of this machine's managed SSH); nothing was trusted")
	case !yes:
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return localArgumentError("pb ssh trust asks for confirmation; outside a terminal pass --yes --account <id>")
		}
		fmt.Fprintf(command.ErrOrStderr(), "Managed SSH on %s will trust certificates for %s (account %s).\nContinue? [y/N] ", host, owner.Email, owner.ID)
		answer, readErr := bufio.NewReader(command.InOrStdin()).ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
			return errors.New("nothing was trusted")
		}
	}
	args, err := json.Marshal(adminapi.BindOwnerArgs{AccountID: owner.ID})
	if err != nil {
		return err
	}
	if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpBindOwner, Args: args}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Managed SSH on %s now trusts %s.\n", host, owner.Email)
	return err
}

// caSetOwner asks the server this computer's Paperboat uses (root's install record, which only an administrator
// writes) whose managed-SSH CA set this machine gets: its owner account and email. A session for another server is
// refused: the user's own config must not choose where the account comes from. The person approving reads the email.
func caSetOwner(ctx context.Context, command *cobra.Command) (caOwner, error) {
	install, err := statedir.ReadInstall()
	if err != nil {
		return caOwner{}, fmt.Errorf("read this computer's Paperboat install: %w", err)
	}
	d, err := buildDeps(actionContext(command, nil))
	if err != nil {
		return caOwner{}, err
	}
	if strings.TrimRight(d.cfg.ServerURL, "/") != strings.TrimRight(install.ControlURL, "/") {
		return caOwner{}, localArgumentError("you are signed in to " + d.cfg.ServerURL + ", but this computer's Paperboat uses " + install.ControlURL + "; sign in there first")
	}
	machineID, err := configuredMachineID()
	if err != nil {
		return caOwner{}, err
	}
	// The session's own token, sent to root's control URL over the elevated transport (system roots, no proxy or CA
	// override from the user's environment): a forged answer would forge the email the administrator confirms.
	credential, err := d.auth.Credential()
	if err != nil {
		return caOwner{}, friendlyCommandError(err)
	}
	client := api.New(install.ControlURL, credential, &http.Client{Transport: hostruntime.ElevatedTransport(), Timeout: 30 * time.Second})
	workspace, err := workspaceForCommandContext(actionContext(command, nil))
	if err == nil {
		err = client.SetWorkspace(workspace)
	}
	if err != nil {
		return caOwner{}, err
	}
	machine, err := client.UserMachine(ctx, machineID)
	if err != nil {
		return caOwner{}, friendlyCommandError(err)
	}
	if !wire.ValidAccountID(machine.CAOwnerAccountID) || machine.CAOwnerEmail == "" {
		return caOwner{}, errors.New("the server did not name the owner of this machine's managed SSH")
	}
	return caOwner{ID: machine.CAOwnerAccountID, Email: machine.CAOwnerEmail}, nil
}

// caOwner is the account (and its email) whose managed-SSH CA set this machine gets.
type caOwner struct{ ID, Email string }
