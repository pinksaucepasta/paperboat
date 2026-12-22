package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// actionHome is `pb` on a terminal: the machines, running sessions and jobs of the account on one menu.
func actionHome(command *cobra.Command) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return commandRejection{reason: commandRejectNoninteractiveHome}
	}
	previousContext := command.Context()
	homeContext, cancelHome := context.WithCancel(previousContext)
	command.SetContext(homeContext)
	defer func() { cancelHome(); command.SetContext(previousContext) }()
	endScreen := selector.BeginScreen(command.ErrOrStderr())
	defer endScreen()
	home := newHomeData(command, nil, false)
	command.SetContext(context.WithValue(homeContext, homeDataKey{}, home))
	return runHomeMenu(command, home)
}

func runHomeMenu(command *cobra.Command, home *homeData) error {
	revealEmail, selected := false, ""
	for {
		selection, err := homeDependenciesOf(command.Context()).menu(homeMenu(command, home, revealEmail, selected))
		if errors.Is(err, selector.ErrCanceled) || errors.Is(err, selector.ErrInterrupted) {
			return nil
		}
		if err != nil {
			return err
		}
		selected = selection.Item.ID
		if selection.Action == "toggle-email" {
			revealEmail = !revealEmail
			continue
		}
		err = runHomeSelection(command, home, selection)
		if errors.Is(err, selector.ErrInterrupted) {
			return nil
		}
		if err == nil || interactiveCanceled(err) {
			continue
		}
		if displayErr := showHomeFailure(command, err); displayErr != nil {
			return displayErr
		}
	}
}

func homeMenu(command *cobra.Command, home *homeData, revealEmail bool, selected string) selector.Options {
	email := "show email"
	if revealEmail {
		email = "hide email"
	}
	ctx := command.Context()
	header, short := homeHeader(command, revealEmail)
	view := home.snapshot()
	items := homeRows(ctx, view)
	if selected == "" && view.known && !view.loaded {
		selected = items[0].ID // the sessions that arrive above it must not take the cursor
	}
	return selector.Options{
		Context: ctx, Stdin: os.Stdin, Output: command.ErrOrStderr(),
		Header: header, ShortHeader: short, HeaderAction: "toggle-email",
		Items: items, Selected: selected, Typed: homeTypedRows,
		Refresh: func(refreshCtx context.Context) ([]selector.Item, error) {
			err := home.refresh(refreshCtx)
			return homeRows(ctx, home.snapshot()), err
		},
		RefreshEvery: homeRefreshEvery, RefreshNow: true,
		Select: "open", Back: "quit",
		Keys: []selector.Key{
			{Key: "tab", Action: "actions", Desc: "actions", Row: true},
			{Key: "ctrl+s", Action: "share", Desc: "share port"},
			{Key: "ctrl+t", Action: "send", Desc: "send files"},
			{Key: "ctrl+f", Action: "pin", Desc: "pin", Row: true},
			{Key: "ctrl+r", Action: "refresh", Desc: "refresh"},
			{Key: "ctrl+e", Action: "toggle-email", Desc: email},
		},
	}
}

// runHomeSelection runs what a key does with the selected row. Enter does the row's main job: connect to
// a machine, go back to a session, open a menu.
func runHomeSelection(command *cobra.Command, home *homeData, selection selector.Result) error {
	kind, id, _ := strings.Cut(selection.Item.ID, ":")
	view := home.snapshot()
	switch selection.Action {
	case "refresh":
		home.expire()
		return nil
	case "share":
		return actionShare(command)
	case "send":
		machine, _ := view.machine(id)
		return actionHomeSend(command, machine)
	case "pin":
		if kind == "machine" || kind == "session" {
			return home.togglePin(command, kind, id)
		}
		return nil
	}
	switch kind {
	case "loading":
		return nil
	case "retry":
		home.reset()
		return nil
	case "login":
		defer home.reset()
		return executeInteractiveCommand(command, []string{"auth", "login"})
	case "setup", "add-machine":
		defer home.expire()
		return executeInteractiveCommand(command, map[string][]string{"setup": {"setup"}, "add-machine": {"machine", "add"}}[kind])
	case "share":
		return shareTarget(command, id)
	case "machine":
		machine, listed := view.machine(id)
		if !listed {
			return nil
		}
		return openMachine(command, home, machine, selection.Action == "actions")
	case "session":
		session, listed := view.session(id)
		if !listed {
			return nil
		}
		defer home.expire()
		if selection.Action == "actions" {
			return actionHomeSessionActions(command, session.target, session.session)
		}
		return attachSession(command, session)
	}
	return runHomeAction(command, home, selection.Item.ID)
}

func runHomeAction(command *cobra.Command, home *homeData, action string) error {
	if name, pinned := strings.CutPrefix(action, "shortcut:"); pinned {
		return runPreferenceFavorite(command, name)
	}
	switch action {
	case "settings":
		defer home.reset()
		return actionHomeSettings(command)
	case "previews":
		return actionShare(command)
	case "services":
		return actionHomeServices(command)
	case "exit-node":
		return actionHomeExit(command)
	case "team":
		return actionHomeTeams(command)
	case "send":
		return actionHomeSend(command, api.UserMachine{})
	case "transfers":
		return actionHomeSentFiles(command)
	case "all-sessions":
		defer home.expire()
		return actionHomeSessions(command)
	case "environment-variables":
		return runEnvironmentVariablesTUI(command)
	case "machines":
		return actionHomeMachines(command)
	case "inbox":
		defer home.expire()
		return actionHomeInbox(command)
	case "doctor":
		return actionHomeDoctor(command)
	default:
		return errors.New("unknown Paperboat action")
	}
}

func versionDisplay(version string) string {
	return brandDisplay(version, "") + "\n"
}

// homeHeader is what stands above home: the boat with version, account and workspace beside it, and the same in one
// line for a short terminal.
func homeHeader(command *cobra.Command, revealEmail bool) (header, short string) {
	saved := signedInAccount(command)
	account := firstNonEmpty(saved.Email, saved.DisplayName, saved.ID, "Not signed in")
	if !revealEmail {
		account = maskEmail(account)
	}
	if workspace, err := effectiveWorkspace(command); err == nil && workspace != "" {
		account += " · " + workspaceDisplayName(workspace)
	}
	return brandDisplay(buildinfo.Version, account), "Paperboat " + buildinfo.Version + " · " + account
}

func workspaceDisplayName(selector string) string {
	if selector == "personal" {
		return "Personal workspace"
	}
	return selector + " workspace"
}

func maskEmail(value string) string {
	local, domain, ok := strings.Cut(value, "@")
	if !ok {
		return value
	}
	maskPart := func(part string) string {
		return strings.Repeat("█", len([]rune(part)))
	}
	domainParts := strings.Split(domain, ".")
	for index, part := range domainParts {
		domainParts[index] = maskPart(part)
	}
	return maskPart(local) + "@" + strings.Join(domainParts, ".")
}

func brandDisplay(version, account string) string {
	art := selector.Boat
	details := []string{"Paperboat", "Version " + version, account}
	artWidth := 0
	for _, line := range art {
		artWidth = max(artWidth, ansi.StringWidth(line))
	}
	lines := make([]string, len(art))
	for index, line := range art {
		lines[index] = line
		if details[index] != "" {
			lines[index] += strings.Repeat(" ", artWidth-ansi.StringWidth(line)+3) + details[index]
		}
	}
	return strings.Join(lines, "\n")
}

func backendForCommand(command *cobra.Command) (*api.Client, error) {
	ctx := actionContext(command, nil)
	d, err := buildDeps(ctx)
	if err != nil {
		return nil, err
	}
	return newWorkspaceAPIClient(ctx, d.cfg.ServerURL, d.auth)
}

func executeInteractiveCommand(parent *cobra.Command, args []string) error {
	command := homeDependenciesOf(parent.Context()).newRoot()
	command.SetIn(parent.InOrStdin())
	command.SetOut(parent.OutOrStdout())
	command.SetErr(parent.ErrOrStderr())
	resolved, ctx, err := preparePreferences(command, interactiveArgs(parent, args), parent.Context())
	if err != nil {
		return err
	}
	command.SetArgs(resolved)
	restore := selector.SuspendScreen(parent.ErrOrStderr())
	defer restore()
	return command.ExecuteContext(ctx)
}
