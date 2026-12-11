package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

func homeItems() []selector.Item {
	return []selector.Item{
		{ID: "machines", Title: "Machines", Description: "Connect, open a terminal, send files"},
		{ID: "sessions", Title: "Terminal sessions", Description: "Reattach or share a running session"},
		{ID: "previews", Title: "Share a local app", Description: "Preview or tunnel a port"},
		{ID: "environment-variables", Title: "Environment variables", Description: "Encrypted variables for your machines"},
		{ID: "inbox", Title: "Team Inbox", Description: "Files teammates want to send you"},
		{ID: "team", Title: "Teams", Description: "Members and invitations"},
		{ID: "send", Title: "File transfers", Description: "Files you sent: status and cancel"},
		{ID: "settings", Title: "Settings", Description: "Account, workspace, appearance, sync"},
		{ID: "doctor", Title: "Diagnostics", Description: "Check setup and connection"},
	}
}

func interactiveCanceled(err error) bool {
	return classifyCommandFailure(err).kind == commandInteractiveCanceled
}

// Build child invocations with the parent's explicit connection settings. Never
// carry unrelated flags (or credentials) from the command that opened the menu.
func interactiveArgs(parent *cobra.Command, args []string) []string {
	result := make([]string, 0, len(args)+4)
	for _, name := range []string{"config", "server", "workspace", "no-customization"} {
		if flag := parent.Flags().Lookup(name); flag != nil && flag.Value.String() != "" {
			if name == "no-customization" {
				if flag.Value.String() == "true" {
					result = append(result, "--no-customization")
				}
				continue
			}
			result = append(result, "--"+name, flag.Value.String())
		}
	}
	return append(result, args...)
}

func actionHomePreviewLaunch(command *cobra.Command) error {
	target, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Share a local app", Description: "Local port, HTTP URL, or absolute Unix socket path", Placeholder: "3000", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error { _, err := parsePreviewTarget(value); return err }})
	if err != nil {
		return err
	}
	access, err := chooseHomeAction(command, "Who can open it?", []selector.Item{
		{ID: "private", Title: "Private", Description: "Only you, signed in"},
		{ID: "team", Title: "Team", Description: "Teammates you grant access"},
		{ID: "public", Title: "Public", Description: "Anyone with the link; HTTPS ends at the Paperboat edge"},
	})
	if err != nil {
		return err
	}
	mode, err := chooseHomeAction(command, "How long should it run?", []selector.Item{
		{ID: "foreground", Title: "Until I close this terminal", Description: "Live view with stop and background keys"},
		{ID: "background", Title: "In the background (expires)", Description: "Runs up to 24 h; not restored after a reboot"},
		{ID: "durable", Title: "Permanent tunnel", Description: "A named address that survives restarts"},
	})
	if err != nil {
		return err
	}
	args := []string{"preview", target}
	if mode.ID == "background" {
		ttl, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Preview lifetime", Description: "A positive duration up to 24h", Initial: "30m", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
			duration, err := time.ParseDuration(value)
			if err != nil || duration <= 0 || duration > previewMaximumTTL {
				return errors.New("enter a duration greater than zero and no longer than 24h")
			}
			return nil
		}})
		if err != nil {
			return err
		}
		args = append(args, "--background", "--ttl", ttl)
	}
	if mode.ID == "durable" {
		name, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Tunnel name", Description: "A stable name for this app", Placeholder: "my-app", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
			if !validTunnelCLIName(value, 63) {
				return errors.New("use 1–63 letters, numbers, dots, underscores, or hyphens; start with a letter or number")
			}
			return nil
		}})
		if err != nil {
			return err
		}
		parsed, _ := parsePreviewTarget(target)
		args = []string{"tunnel", "create", name, "--from", formatPreviewTarget(parsed)}
	}
	if access.ID != "public" {
		args = append(args, "--"+access.ID)
	}
	if mode.ID == "foreground" {
		return executeInteractiveCommand(command, args)
	}
	return runHomeResult(command, args)
}

func actionHomePreviews(command *cobra.Command) error {
	for {
		choice, err := chooseHomeAction(command, "Share a local app", []selector.Item{
			{ID: "new", Title: "Share a local app", Description: "Pick a port, who can open it and for how long", Action: true},
			{ID: "previews", Title: "Running previews", Description: "Links, time left, stop"},
			{ID: "tunnels", Title: "Tunnels", Description: "Permanent addresses: status, routes, domains"},
		})
		if err != nil {
			return err
		}
		switch choice.ID {
		case "new":
			err = actionHomePreviewLaunch(command)
		case "previews":
			err = actionHomePreviewList(command)
		case "tunnels":
			err = actionHomeTunnelList(command)
		}
		if interactiveCanceled(err) {
			continue
		}
		if err != nil {
			if err = showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func actionHomePreviewList(command *cobra.Command) error {
	client, err := previewDependenciesOf(command).client(command)
	if err != nil {
		return err
	}
	cursor := ""
	history := []string{}
	filters := url.Values{}
	for {
		var page api.PreviewLeasePage
		err := homeLoading(command, "Running previews", "Loading previews", func(ctx context.Context) error {
			var err error
			page, err = client.ListPreviewLeasesFiltered(ctx, cursor, 50, filters)
			return err
		})
		if err != nil {
			return err
		}
		items := make([]selector.Item, 0, len(page.Items)+2)
		for _, lease := range page.Items {
			items = append(items, selector.Item{ID: lease.ID, Title: lease.Endpoint, Description: preferenceDetails(command.Context(), "previews", map[string]string{"state": lease.State, "access": lease.AccessMode, "id": lease.ID})})
		}
		items = append(items, selector.Item{ID: "refresh", Title: "Refresh", Action: true})
		items = append(items, selector.Item{ID: "filter", Title: "Filter inventory", Description: "Name, state and owner", Action: true})
		if len(history) > 0 {
			items = append(items, selector.Item{ID: "previous", Title: "Previous page", Action: true})
		}
		if page.NextCursor != "" {
			items = append(items, selector.Item{ID: "next", Title: "Next page", Action: true})
		}
		choice, err := chooseHomeAction(command, "Running previews", items)
		if err != nil {
			return err
		}
		if choice.ID == "filter" {
			updated, err := promptInventoryFilters(command, filters)
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			filters = updated
			cursor = ""
			history = nil
			continue
		}
		if choice.ID == "previous" {
			cursor = history[len(history)-1]
			history = history[:len(history)-1]
			continue
		}
		if choice.ID == "refresh" {
			cursor = ""
			history = nil
			continue
		}
		if choice.ID == "next" {
			if page.NextCursor == cursor || slicesContainCursor(history, page.NextCursor) {
				return errors.New("inventory pagination did not advance")
			}
			history = append(history, cursor)
			cursor = page.NextCursor
			continue
		}
		action, err := chooseHomeAction(command, "Preview "+choice.Title, []selector.Item{{ID: "status", Title: "Details", Description: "Current readiness, URL, target, and expiry"}, {ID: "stop", Title: "Stop preview", Description: "End this temporary preview"}})
		if interactiveCanceled(err) {
			continue
		}
		if err != nil {
			return err
		}
		if action.ID == "stop" {
			yes, err := homeDependenciesOf(command.Context()).confirm(prompt.ConfirmOptions{Title: "Stop this preview?", Description: choice.Title, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()})
			if err != nil {
				return err
			}
			if !yes {
				continue
			}
		}
		err = runHomeResult(command, []string{"preview", action.ID, choice.ID})
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

// tunnelHomeActions lists one tunnel's actions; Pause or Resume follows its state.
func tunnelHomeActions(paused bool) []selector.Item {
	toggle := selector.Item{ID: "pause", Title: "Pause", Description: "Stop new traffic; keep its settings"}
	if paused {
		toggle = selector.Item{ID: "resume", Title: "Resume", Description: "Serve its routes again"}
	}
	return []selector.Item{
		{ID: "status", Title: "Status", Description: "Health, address and settings"},
		{ID: "route", Title: "Routes", Description: "Where traffic goes"},
		{ID: "domain", Title: "Domains", Description: "Hostnames, DNS and certificates"},
		{ID: "logs", Title: "Activity", Description: "Recent tunnel events"},
		toggle,
		{ID: "delete", Title: "Delete tunnel", Description: "Remove it; your DNS records stay"},
	}
}

func actionHomeTunnelList(command *cobra.Command) error {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return err
	}
	cursor := ""
	history := []string{}
	filters := url.Values{}
	for {
		var page api.TunnelPage
		err := homeLoading(command, "Tunnels", "Loading tunnels", func(ctx context.Context) error {
			var err error
			page, err = client.ListTunnelsV1Filtered(ctx, cursor, 50, filters)
			return err
		})
		if err != nil {
			return err
		}
		items := make([]selector.Item, 0, len(page.Items)+3)
		for _, tunnel := range page.Items {
			items = append(items, selector.Item{ID: tunnel.ID, Title: tunnel.Name, Description: preferenceDetails(command.Context(), "tunnels", map[string]string{"state": tunnel.DesiredState, "access": tunnel.AccessMode, "endpoint": tunnel.StableEndpoint})})
		}
		items = append(items, selector.Item{ID: "refresh", Title: "Refresh", Action: true})
		items = append(items, selector.Item{ID: "filter", Title: "Filter inventory", Description: "Name, state and owner", Action: true})
		if len(history) > 0 {
			items = append(items, selector.Item{ID: "previous", Title: "Previous page", Action: true})
		}
		if page.NextCursor != "" {
			items = append(items, selector.Item{ID: "next", Title: "Next page", Action: true})
		}
		choice, err := chooseHomeAction(command, "Tunnels", items)
		if err != nil {
			return err
		}
		if choice.ID == "filter" {
			updated, err := promptInventoryFilters(command, filters)
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			filters = updated
			cursor = ""
			history = nil
			continue
		}
		if choice.ID == "previous" {
			cursor = history[len(history)-1]
			history = history[:len(history)-1]
			continue
		}
		if choice.ID == "refresh" {
			cursor = ""
			history = nil
			continue
		}
		if choice.ID == "next" {
			if page.NextCursor == cursor || slicesContainCursor(history, page.NextCursor) {
				return errors.New("inventory pagination did not advance")
			}
			history = append(history, cursor)
			cursor = page.NextCursor
			continue
		}
		paused := slices.ContainsFunc(page.Items, func(tunnel api.Tunnel) bool { return tunnel.ID == choice.ID && tunnel.DesiredState == "paused" })
		for {
			action, err := chooseHomeAction(command, choice.Title, tunnelHomeActions(paused))
			if interactiveCanceled(err) {
				break
			}
			if err != nil {
				return err
			}
			args := []string{"tunnel", action.ID, choice.ID}
			run := runHomeResult
			switch action.ID {
			case "status":
				run = func(parent *cobra.Command, _ []string) error {
					return runHomeResults(parent, "Tunnel "+choice.Title, []string{"tunnel", "show", choice.ID}, []string{"tunnel", "status", choice.ID})
				}
			case "route", "domain":
				if err := actionHomeTunnelInventory(command, client, choice.ID, action.ID); !interactiveCanceled(err) {
					return err
				}
				continue
			case "delete":
				// The CLI asks, naming the tunnel and what is removed.
				args = append(args, "--wait")
				run = runConfirmingHomeResult
			case "pause", "resume":
				args = append(args, "--wait")
				yes, confirmErr := homeDependenciesOf(command.Context()).confirm(prompt.ConfirmOptions{Title: strings.ToUpper(action.ID[:1]) + action.ID[1:] + " tunnel " + choice.Title + "?", Description: action.Description, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()})
				if confirmErr != nil {
					if interactiveCanceled(confirmErr) {
						continue
					}
					return confirmErr
				}
				if !yes {
					continue
				}
			}
			err = run(command, args)
			if err == nil && (action.ID == "pause" || action.ID == "resume") {
				paused = action.ID == "pause"
			}
			if err != nil {
				if errors.Is(err, selector.ErrInterrupted) {
					return err
				}
				if !interactiveCanceled(err) {
					if err := showHomeFailure(command, err); err != nil {
						return err
					}
				}
				continue
			}
			if action.ID == "delete" {
				break
			}
		}
	}
}

// The catalog is derived from Cobra, so newly shipped commands are discoverable
// without maintaining another command registry in the home screen.
func interactiveCommandItems(root *cobra.Command, prefix []string) []selector.Item {
	var items []selector.Item
	var walk func(*cobra.Command, []string)
	walk = func(command *cobra.Command, path []string) {
		if command.Hidden || command.Deprecated != "" {
			return
		}
		if len(path) > 0 && command.Runnable() && (len(prefix) == 0 || strings.HasPrefix(strings.Join(path, " ")+" ", strings.Join(prefix, " ")+" ")) {
			items = append(items, selector.Item{ID: strings.Join(path, " "), Title: strings.Join(path, " "), Description: command.Short, Search: command.Use})
		}
		for _, child := range command.Commands() {
			walk(child, append(append([]string(nil), path...), child.Name()))
		}
	}
	walk(root, nil)
	return items
}

func interactiveStreaming(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 1 && (args[0] == "config" || args[0] == "env" || args[0] == "session" || args[0] == "machine" || args[0] == "environments" || args[0] == "daemon") {
		return true
	}
	switch args[0] {
	case "new", "connect", "ssh", "scp", "sftp", "rsync", "exec", "preview", "access", "auth", "setup", "pair", "uninstall":
		return true
	}
	if args[0] == "daemon" && len(args) > 1 && args[1] == "run" {
		return true
	}
	if args[0] == "send" && len(args) > 1 {
		switch args[1] {
		case "list", "status", "cancel", "destination":
		default:
			return true
		}
	}
	for _, arg := range args {
		if arg == "--watch" || arg == "--follow" || arg == "--ephemeral" || arg == "attach" || arg == "login" {
			return true
		}
	}
	return false
}

// Bound retained command output while preserving writer success: truncating a
// view must never cause a completed mutation to be reported as failed.
type homeOutput struct {
	mu        sync.Mutex
	data      []byte
	truncated bool
}

const homeOutputLimit = 128 << 10

func (b *homeOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(p), homeOutputLimit-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}
func (b *homeOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	value := string(b.data)
	if b.truncated {
		value += "\nOutput truncated. Run this command directly to save its full output."
	}
	return value
}

func runHomeResult(parent *cobra.Command, args []string) error {
	return runHomeResults(parent, "pb "+strings.Join(args[:min(2, len(args))], " "), args)
}

// runHomeResults runs commands in order and shows their output as one result; it stops at
// the first failure.
func runHomeResults(parent *cobra.Command, title string, commands ...[]string) error {
	var texts []string
	var err error
	for _, args := range commands {
		var text string
		if text, err = runHomeCapture(parent, args); interactiveCanceled(err) || classifyCommandFailure(err).kind == commandCanceled {
			return err
		}
		texts = append(texts, text)
		if err != nil {
			break
		}
	}
	text := strings.Join(texts, "\n\n")
	if err != nil {
		if message := homeFailureMessage(parent, err); message != "" {
			text += "\n\n" + message
		}
	} else if line, ok := homeNotice(text); ok {
		selector.SetNotice(line)
		return nil
	}
	if displayErr := showHomeText(parent, title, text); displayErr != nil {
		return errors.Join(err, displayErr)
	}
	if err != nil {
		observeHomeFailure(parent, err)
		return &homeResultError{Err: err}
	}
	return nil
}

func runHomeCapture(parent *cobra.Command, args []string) (string, error) {
	output := &homeOutput{}
	child := homeDependenciesOf(parent.Context()).newRoot()
	child.SetIn(parent.InOrStdin())
	child.SetOut(output)
	child.SetErr(parent.ErrOrStderr())
	resolved, ctx, err := preparePreferences(child, interactiveArgs(parent, args), parent.Context())
	if err != nil {
		return "", err
	}
	child.SetArgs(resolved)
	restore := selector.SuspendScreen(parent.ErrOrStderr())
	err = child.ExecuteContext(ctx)
	restore()
	return strings.TrimSpace(output.String()), err
}

// homeNotice reports a successful command's output as a one-line notice for the next
// menu when it is empty or a single short line; anything longer is a result to read.
func homeNotice(text string) (string, bool) {
	if text == "" {
		return "Completed successfully.", true
	}
	if strings.ContainsRune(text, '\n') || ansi.StringWidth(text) > 100 {
		return "", false
	}
	return text, true
}

type homeResultError struct{ Err error }

func (e *homeResultError) Error() string {
	return "interactive command failed; the result was displayed"
}
func (e *homeResultError) Unwrap() error { return e.Err }

func showHomeFailure(command *cobra.Command, err error) error {
	if homeFailureAlreadyDisplayed(err) {
		return nil
	}
	if displayErr := showHomeText(command, "Action needs attention", homeFailureMessage(command, err)+"\n\nYour menu is still available. Go back to adjust the input or retry."); displayErr != nil {
		return errors.Join(err, displayErr)
	}
	observeHomeFailure(command, err)
	return nil
}

type homeTextModel struct {
	ctx            context.Context
	title, content string
	view           viewport.Model
	width, height  int
	interrupted    bool
}

func (m homeTextModel) Init() tea.Cmd { return selector.RequestBackground() }
func (m homeTextModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.BackgroundColorMsg:
		selector.ObserveBackground(msg)
	case tea.WindowSizeMsg:
		m.width = max(1, msg.Width)
		m.height = max(1, msg.Height)
		m.view.SetWidth(m.width)
		m.view.SetHeight(max(1, m.height-4))
		m.view.SetContent(ansi.Hardwrap(m.content, m.width, true))
	case tea.KeyPressMsg:
		leave, _, _ := m.bindings()
		if key.Matches(msg, leave) {
			return m, tea.Quit
		}
		if selector.KeyMatches(m.ctx, "up", msg.String()) {
			m.view.ScrollUp(1)
			return m, nil
		}
		if selector.KeyMatches(m.ctx, "down", msg.String()) {
			m.view.ScrollDown(1)
			return m, nil
		}
		if msg.String() == "ctrl+c" {
			m.interrupted = true
			return m, tea.Quit
		}
	}
	var cmd tea.Cmd
	m.view, cmd = m.view.Update(message)
	return m, cmd
}

// bindings are the viewer's keys: Update matches them and the footer is drawn from them.
func (m homeTextModel) bindings() (leave, scroll, page key.Binding) {
	back := selector.Binding(m.ctx, "back", "back")
	leave = selector.Extend(back, "back", selector.Binding(m.ctx, "select", "").Keys()...)
	return leave, selector.Move(m.ctx, "scroll"), selector.Hint("PgUp/PgDn", "page", "pgup", "pgdown")
}

func (m homeTextModel) View() tea.View { return selector.NewView(m.ctx, m.render()) }
func (m homeTextModel) render() string {
	title := selector.TitleStyle(m.ctx).Render(ansi.Truncate(m.title, m.width, "…"))
	leave, scroll, page := m.bindings()
	rendered := title + "\n\n" + m.view.View() + "\n" + ansi.Truncate(selector.Footer(m.width, scroll, page, leave), m.width, "…")
	lines := strings.Split(rendered, "\n")
	return strings.Join(lines[:min(len(lines), max(1, m.height))], "\n")
}

// sanitizeHomeText strips terminal escape sequences and control runes
// (keeping newline and tab) from command/API output; the viewer owns all
// terminal control sequences.
func sanitizeHomeText(content string) string {
	content = ansi.Strip(content)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 32 && r != 127 {
			return r
		}
		return -1
	}, content)
}

func renderHomeText(command *cobra.Command, title, content string) error {
	content = sanitizeHomeText(content)
	view := viewport.New(viewport.WithWidth(80), viewport.WithHeight(20))
	view.SetContent(ansi.Hardwrap(content, 80, true))
	options := append(selector.ProgramOptions(os.Stdin, command.ErrOrStderr()), tea.WithContext(command.Context()))
	result, err := tea.NewProgram(homeTextModel{ctx: command.Context(), title: title, content: content, view: view, width: 80, height: 24}, options...).Run()
	if err != nil {
		return homeProgramFailure(command.Context(), err)
	}
	if result.(homeTextModel).interrupted {
		return selector.ErrInterrupted
	}
	return nil
}

var _ io.Writer = (*homeOutput)(nil)

func actionHomeTunnelInventory(command *cobra.Command, client *api.Client, tunnelID, kind string) error {
	cursor := ""
	history := []string{}
	for {
		items := []selector.Item{}
		details := map[string]string{}
		next := ""
		err := homeLoading(command, "Tunnel "+kind, "Loading "+kind, func(ctx context.Context) error {
			switch kind {
			case "route":
				page, err := client.ListTunnelRoutesV1(ctx, tunnelID, cursor, 100)
				if err != nil {
					return err
				}
				next = page.NextCursor
				for _, item := range page.Items {
					description := item.Protocol + " · " + item.DesiredState + " · " + item.Origin.Scheme + "://" + item.Origin.Address
					items = append(items, selector.Item{ID: item.ID, Title: item.Name, Description: description})
					details[item.ID] = description + "\nID: " + item.ID + "\nHost match: " + item.HostMatch.Type + " " + item.HostMatch.Hostname
				}
			case "domain":
				page, err := client.ListTunnelDomainsV1(ctx, tunnelID, cursor, 100)
				if err != nil {
					return err
				}
				next = page.NextCursor
				for _, item := range page.Items {
					description := item.State + " · certificate " + item.Certificate.State
					items = append(items, selector.Item{ID: item.ID, Title: item.Hostname, Description: description})
					details[item.ID] = description + "\nDNS target: " + item.DNS.Target + "\nID: " + item.ID
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		items = append(items, selector.Item{ID: "refresh", Title: "Refresh", Action: true})
		if len(history) > 0 {
			items = append(items, selector.Item{ID: "previous", Title: "Previous page", Action: true})
		}
		if next != "" {
			items = append(items, selector.Item{ID: "next", Title: "Next page", Action: true})
		}
		choice, err := chooseHomeAction(command, "Tunnel "+kind, items)
		if err != nil {
			return err
		}
		switch choice.ID {
		case "refresh":
			cursor = ""
			history = nil
		case "previous":
			cursor = history[len(history)-1]
			history = history[:len(history)-1]
		case "next":
			if next == cursor || slicesContainCursor(history, next) {
				return errors.New("tunnel pagination did not advance")
			}
			history = append(history, cursor)
			cursor = next
		default:
			if err := showHomeText(command, choice.Title, details[choice.ID]); err != nil {
				return err
			}
		}
	}
}

func actionHomeTeams(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	for {
		var teams []api.Team
		var received []api.TeamInvitation
		if err := homeLoading(command, "Teams", "Loading teams", func(ctx context.Context) (err error) {
			if teams, err = client.ListTeams(ctx); err == nil {
				received, err = client.TeamInvitations(ctx, "")
			}
			return err
		}); err != nil {
			return err
		}
		items := teamHomeItems(teams, len(received))
		choice, err := homeDependenciesOf(command.Context()).chooseItem(selector.Options{Context: command.Context(), Title: "Teams", Items: items, Empty: "You are not in a team yet.", Stdin: os.Stdin, Output: command.ErrOrStderr()})
		if err != nil {
			return err
		}
		if choice.ID == "invitations" {
			err = actionHomeInvitations(command, "", false)
		} else {
			index := slices.IndexFunc(teams, func(team api.Team) bool { return team.TeamID == choice.ID })
			err = actionHomeTeam(command, teams[index])
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

// teamHomeItems lists your teams, then received invitations when there are any.
func teamHomeItems(teams []api.Team, invitations int) []selector.Item {
	items := make([]selector.Item, 0, len(teams)+1)
	for _, team := range teams {
		items = append(items, selector.Item{ID: team.TeamID, Title: firstNonEmpty(team.Name, team.TeamID), Description: fmt.Sprintf("%s · %d members", firstNonEmpty(team.MyRole, "member"), team.MemberCount)})
	}
	if invitations > 0 {
		items = append(items, selector.Item{ID: "invitations", Title: fmt.Sprintf("Invitations (%d)", invitations), Description: "Teams that invited you", Action: true})
	}
	return items
}

func actionHomeTeam(command *cobra.Command, team api.Team) error {
	teamID, name := team.TeamID, firstNonEmpty(team.Name, team.TeamID)
	for {
		action, err := chooseHomeAction(command, name, []selector.Item{
			{ID: "members", Title: "Members", Description: "Who is in the team and their roles"},
			{ID: "invite", Title: "Invite", Description: "Invite someone by email"},
			{ID: "sent", Title: "Sent invitations", Description: "Review or cancel invitations"},
			{ID: "leave", Title: "Leave team", Description: "Remove yourself from this team"},
		})
		if err != nil {
			return err
		}
		switch action.ID {
		case "members":
			err = runHomeResult(command, []string{"team", "get", teamID})
		case "invite":
			var email string
			email, err = homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Invite to " + name, Description: "Email address", Placeholder: "name@example.test", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()}) // pb team invite validates it
			if err == nil {
				err = runHomeResult(command, []string{"team", "invite", teamID, strings.TrimSpace(email)})
			}
		case "sent":
			err = actionHomeInvitations(command, teamID, true)
		case "leave":
			if err = runConfirmingHomeResult(command, []string{"team", "leave", teamID, "--generation", fmt.Sprint(team.Generation)}); err == nil {
				return nil
			}
		}
		if errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func actionHomeInvitations(command *cobra.Command, team string, sent bool) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	for {
		var invitations []api.TeamInvitation
		if err := homeLoading(command, "Invitations", "Loading invitations", func(loadCtx context.Context) error {
			var listErr error
			invitations, listErr = client.TeamInvitations(loadCtx, team)
			return listErr
		}); err != nil {
			return err
		}
		items := []selector.Item{}
		byID := map[string]api.TeamInvitation{}
		for _, item := range invitations {
			items = append(items, selector.Item{ID: item.InvitationID, Title: item.TeamID, Description: item.AccountID + " · expires " + relativeTimestamp(item.ExpiresAt)})
			byID[item.InvitationID] = item
		}
		title := "Invitations"
		if sent {
			title = "Sent invitations"
		}
		items = append(items, selector.Item{ID: "refresh", Title: "Refresh", Action: true})
		choice, err := chooseHomeAction(command, title, items)
		if err != nil {
			return err
		}
		if choice.ID == "refresh" {
			continue
		}
		item := byID[choice.ID]
		var action string
		var args []string
		if sent {
			action = "cancel"
			args = []string{"team", "cancel-invite", item.TeamID, item.InvitationID}
		} else {
			choice, err := chooseHomeAction(command, "Invitation to "+item.TeamID, []selector.Item{{ID: "accept", Title: "Accept", Description: "Join this team"}, {ID: "decline", Title: "Decline"}})
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			action = choice.ID
			args = []string{"team", action, item.InvitationID}
		}
		yes, err := homeDependenciesOf(command.Context()).confirm(prompt.ConfirmOptions{Title: strings.ToUpper(action[:1]) + action[1:] + " invitation?", Description: item.TeamID + " · " + item.AccountID, Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr()})
		if interactiveCanceled(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !yes {
			continue
		}
		if err := runHomeResult(command, args); err != nil {
			return err
		}
	}
}

func slicesContainCursor(cursors []string, cursor string) bool {
	for _, previous := range cursors {
		if previous == cursor {
			return true
		}
	}
	return false
}
func promptInventoryFilters(command *cobra.Command, current url.Values) (url.Values, error) {
	result := url.Values{}
	for _, field := range []struct{ key, title, description string }{
		{"q", "Search resources", "Name or ID; empty matches all"},
		{"state", "Resource state", "Exact resource state; empty matches all"},
		{"owner", "Resource owner", "mine, shared, or an authorized account ID; empty matches all"},
	} {
		value, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: field.title, Description: field.description, Initial: current.Get(field.key), Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr()})
		if err != nil {
			return nil, err
		}
		if value = strings.TrimSpace(value); value != "" {
			result.Set(field.key, value)
		}
	}
	return result, nil
}
