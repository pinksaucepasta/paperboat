package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// sshTrustCommand is `pb ssh trust`: on Windows SYSTEM writes PaperboatSshd's CAs and trusts only CA sets signed for
// the account an administrator named (bind-owner). pb pair and recipe pairing name it; this names the signed-in
// account by hand, after an administrator saw its email.
func sshTrustCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "trust",
		Short: "Let managed SSH on this Windows computer trust your Paperboat account (administrator)",
		Args:  commandArgs(cobra.NoArgs),
		RunE:  actionSSHTrust,
	}
	command.Flags().Bool("yes", false, "trust without asking (needs --account)")
	command.Flags().String("account", "", "the account id --yes must match")
	return command
}

// Test seams.
var (
	sshTrustWindows  = runtime.GOOS == "windows"
	sshTrustElevated = elevation.IsCurrentProcessElevated
	sshTrustAccount  = signedInAccount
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
	me, err := sshTrustAccount(ctx, command)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	yes, _ := command.Flags().GetBool("yes")
	account, _ := command.Flags().GetString("account")
	switch {
	case yes && strings.TrimSpace(account) != me.ID:
		return localArgumentError("pb ssh trust --yes needs --account " + me.ID + " (the signed-in account " + me.Email + "); nothing was trusted")
	case !yes:
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return localArgumentError("pb ssh trust asks for confirmation; outside a terminal pass --yes --account <id>")
		}
		fmt.Fprintf(command.ErrOrStderr(), "Managed SSH on %s will trust certificates for %s (account %s).\nContinue? [y/N] ", host, me.Email, me.ID)
		answer, readErr := bufio.NewReader(command.InOrStdin()).ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
			return errors.New("nothing was trusted")
		}
	}
	args, err := json.Marshal(adminapi.BindOwnerArgs{AccountID: me.ID})
	if err != nil {
		return err
	}
	if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpBindOwner, Args: args}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Managed SSH on %s now trusts %s.\n", host, me.Email)
	return err
}

// signedInAccount asks the server this computer's Paperboat uses (root's install record, which only an administrator
// writes) who the signed-in session is. A session for another server is refused: the user's own config must not choose
// where the account comes from.
func signedInAccount(ctx context.Context, command *cobra.Command) (api.Me, error) {
	install, err := statedir.ReadInstall()
	if err != nil {
		return api.Me{}, fmt.Errorf("read this computer's Paperboat install: %w", err)
	}
	d, err := buildDeps(actionContext(command, nil))
	if err != nil {
		return api.Me{}, err
	}
	if strings.TrimRight(d.cfg.ServerURL, "/") != strings.TrimRight(install.ControlURL, "/") {
		return api.Me{}, localArgumentError("you are signed in to " + d.cfg.ServerURL + ", but this computer's Paperboat uses " + install.ControlURL + "; sign in there first")
	}
	client, err := backendForCommand(command)
	if err != nil {
		return api.Me{}, err
	}
	me, err := client.Me(ctx)
	if err != nil {
		return api.Me{}, friendlyCommandError(err)
	}
	if me.ID == "" || me.Email == "" {
		return api.Me{}, errors.New("the server did not name the signed-in account")
	}
	return me, nil
}
