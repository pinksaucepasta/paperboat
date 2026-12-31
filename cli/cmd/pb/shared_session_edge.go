package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/spf13/cobra"
)

// A terminal shared by email or with a join code gives no access to its machine, so pb opens it as the console does:
// through the edge, encrypted to the machine, by a ticket for that terminal alone.

// sharedByEmail are the terminals that an email, or a team's link, shares with the account. No workspace lists the first.
func sharedByEmail(ctx context.Context, client *api.Client, filters url.Values) ([]api.SharedTerminalSession, error) {
	if workspaceExplicit(ctx) || filters.Get("owner") == "mine" {
		return nil, nil
	}
	everywhere, err := client.ForWorkspace("")
	if err != nil {
		return nil, err
	}
	asked := url.Values{"owner": {"shared"}}
	for key, values := range filters {
		asked[key] = values
	}
	sessions, err := everywhere.SharedTerminalSessionsFiltered(ctx, asked)
	if err != nil {
		return nil, err
	}
	shared := sessions[:0]
	for _, session := range sessions {
		if session.BrowserOnly {
			shared = append(shared, session)
		}
	}
	return shared, nil
}

// sharedTerminalID is the terminal a person names by its ID or by the link they were sent; site is that link's console.
func sharedTerminalID(value string) (id, site string, err error) {
	id = strings.TrimSpace(value)
	if link, parseErr := url.Parse(id); parseErr == nil && link.Host != "" {
		section, rest, _ := strings.Cut(strings.Trim(link.Path, "/"), "/")
		if section != "terminal" && section != "terminals" {
			return "", "", localArgumentError("this is not a link to a shared terminal")
		}
		id, site = rest, link.Scheme+"://"+link.Host
	}
	if !validTeamCLIIdentifier(id) {
		return "", "", localArgumentError("use the ID or the link of a shared terminal")
	}
	return id, site, nil
}

// edgeJoiner finds out how terminal id is shared with the account. It is nil when a direct connection is the way; a
// terminal that is not shared with the account asks for its join code.
func edgeJoiner(c *cobra.Command, client *api.Client, id, site string) (*browserterminal.Joiner, error) {
	ctx := c.Context()
	client, err := client.ForWorkspace("")
	if err != nil {
		return nil, err
	}
	session, lookupErr := client.TerminalSharing(ctx, id)
	coded := apiErrorCode(lookupErr) == "terminal_session_not_found"
	if site == "" && !coded && (lookupErr != nil || !session.BrowserOnly) {
		return nil, nil // the direct way finds it, or says what is wrong
	}
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return nil, err
	}
	console, err := url.Parse(configuration.ConsoleURL)
	if err != nil || console.Host == "" {
		return nil, errors.New("the server names no console address")
	}
	origin := console.Scheme + "://" + console.Host
	if site != "" && !strings.EqualFold(site, origin) {
		return nil, localArgumentError("this link belongs to another Paperboat server than the one pb is signed in to")
	}
	guest := ""
	if coded {
		code, err := joinCode(c)
		if err != nil {
			return nil, err
		}
		if guest, err = client.JoinTerminalWithCode(ctx, id, code); err != nil {
			return nil, err
		}
	} else if lookupErr != nil || !session.BrowserOnly {
		return nil, nil
	}
	policy := httptransport.DevelopmentConfig()
	policy.ForceAttemptHTTP2 = false // a WebSocket
	policy.UserAgent = "paperboat/" + buildinfo.Version
	transport, err := httptransport.New(policy)
	if err != nil {
		return nil, err
	}
	return &browserterminal.Joiner{SessionID: id, Origin: origin, Transport: transport, Ticket: func(ctx context.Context, key string) (api.TerminalTicket, error) {
		return client.TerminalTicket(ctx, id, guest, key)
	}}, nil
}

// joinCode asks for the code, or reads it from standard input in a script. It is never an argument: those stay in the
// shell's history.
func joinCode(c *cobra.Command) (string, error) {
	const ask = "This terminal isn't shared with your account. Enter its join code"
	var code string
	if input, ok := c.InOrStdin().(*os.File); ok && environmentVariableTerminal(c) {
		typed, err := prompt.Secret(prompt.SecretOptions{Context: c.Context(), Title: ask, Stdin: input, Output: c.ErrOrStderr(), MaxBytes: 128})
		if err != nil {
			return "", err
		}
		code = strings.TrimSpace(string(typed))
	} else {
		code = readAnswer(c)
	}
	if code == "" {
		return "", localArgumentError("this terminal isn't shared with your account; to join with a code, enter it when asked or send it on standard input")
	}
	return code, nil
}

func joinThroughEdge(c *cobra.Command, d *deps, joiner *browserterminal.Joiner) error {
	ctx, w := c.Context(), c.ErrOrStderr()
	endDial := hostruntimecmd.StartWaitStep(w, fmt.Sprintf("Connecting to shared terminal %s...", joiner.SessionID))
	first, err := joiner.Dial(ctx)
	endDial(err == nil)
	if err != nil {
		return err
	}
	var viewOnly atomic.Bool
	viewOnly.Store(first.ViewOnly())
	role := "interactive"
	if first.ViewOnly() {
		role = "view only; Ctrl-C detaches"
	}
	if _, err := fmt.Fprintf(w, "%s\nShared terminal %s · %s.\n", terminalSharingNotice, joiner.SessionID, role); err != nil {
		return terminalSharingWithCleanup(terminalSharingOutputFailure(err), first.Close())
	}
	conn := tunnel.NewReconnectingConn(ctx, first, tunnel.ReattachAttempts(d.cfg.Connect.DialRetries), time.Duration(d.cfg.Connect.DialRetrySeconds)*time.Second, func(ctx context.Context) (tunnel.Conn, error) {
		next, err := joiner.Dial(ctx)
		if err != nil {
			return nil, edgeRedialError(err)
		}
		if viewOnly.Swap(next.ViewOnly()) != next.ViewOnly() {
			fmt.Fprintln(w, sharedRoleNotice(next.ViewOnly()))
		}
		return next, nil
	})
	return runSharedTerminal(c, d, conn, viewOnly.Load)
}

// edgeRedialError ends the terminal once its person was signed out or lost access; any other failure may pass.
func edgeRedialError(err error) error {
	var refused *api.APIError
	if errors.Is(err, config.ErrNoCredentials) || errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
		return tunnel.Revoked(accessEndedError{reason: "pb is signed out. Run pb login and join again.", cause: err})
	}
	return reconnectResolveError(err)
}
