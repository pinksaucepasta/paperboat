package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Seams: Windows with the Paperboat service installed (root\ exists), and the call to it.
var (
	serviceOwnerApplies = func() bool {
		if runtime.GOOS != "windows" {
			return false // Unix: sshd reads the login user's own files; nothing is pinned
		}
		installed, err := statedir.Installed()
		return err == nil && installed
	}
	serviceOwnerCall = adminapi.Call
	// serviceRegisteredWith is this computer's machine on issuer's server, the one the service uses; "" when it is none.
	serviceRegisteredWith = func(issuer string) (machineID string, err error) {
		return localRegisteredMachine(&config.Config{ServerURL: issuer})
	}
)

// pinServiceOwner is pb login's last step on Windows: the Paperboat service pins the signed-in account for managed
// SSH (bind-owner). Trust is per OS user, as in Tailscale (ipn/ipnserver/server.go:336-352, the ipnauth same-SID
// rule): the service takes the request only from the recorded login user's own processes, and checks the stored
// session's token with its own server (GET /v1/me) before it pins. A sign-in to another server than this computer's
// sends nothing. A failure never undoes the sign-in; SSH to this computer keeps saying to run pb login.
func pinServiceOwner(ctx context.Context, w io.Writer, store config.ProfileStore, issuer string, account config.Account) {
	if !serviceOwnerApplies() {
		return
	}
	machineID, err := serviceRegisteredWith(issuer)
	if err != nil || machineID == "" {
		return // not a machine on this server: its token is not the service's to check
	}
	err = func() error {
		credential, err := store.CredentialFor(issuer)
		if err != nil {
			return err
		}
		args, err := json.Marshal(adminapi.BindOwnerArgs{AccountID: account.ID, Email: account.Email, AccessToken: credential.AccessToken, Issuer: issuer, MachineID: machineID})
		if err != nil {
			return err
		}
		_, err = serviceOwnerCall(ctx, adminapi.Request{Op: adminapi.OpBindOwner, Args: args})
		return err
	}()
	var role *adminapi.RoleError
	switch {
	case err == nil:
	case errors.As(err, &role):
		who := role.LoginUser
		if who == "" {
			who = "the user it was installed for"
		}
		fmt.Fprintf(w, "Signed in, but managed SSH on this computer follows the sign-in of its Paperboat user (%s), not this account's; run pb login as that user to change it.\n", who)
	case errors.Is(err, adminapi.ErrUnavailable):
		fmt.Fprintln(w, "Signed in, but the Paperboat service is not running, so managed SSH to this computer is not set up. Start it, then run pb login again.")
	default:
		fmt.Fprintf(w, "Signed in, but managed SSH on this computer could not be set up for %s: %v. Run pb login again to retry.\n", firstNonEmpty(account.Email, account.ID), err)
	}
}
