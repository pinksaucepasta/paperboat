package main

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// homeItems are the parts of home in their default order; Settings can reorder and hide them. "sessions" and
// "machines" stand for the rows homeRows lists there. A new area is one row here, its ID in preferences' homeIDs, and
// its screen in runHomeAction; what it does to one machine is a row of machineMenu.
func homeItems() []selector.Item {
	const group = "More"
	return []selector.Item{
		{ID: "sessions", Title: "Running sessions"},
		{ID: "machines", Title: "Machines"},
		{ID: "share", Group: group, Title: "Share a port", Description: "Get a link to an app on this computer", Search: "tunnel link url expose"},
		{ID: "send", Group: group, Title: "Send files", Description: "To one of your machines", Search: "upload copy transfer"},
		{ID: "services", Group: group, Title: "Services", Description: "Names for ports, and hosts on your machines' networks", Search: "name port local private access front desk nas printer lan network publish discover wake 127.100"},
		{ID: "exit-node", Group: group, Title: "Exit node", Description: "Use the internet through a machine", Search: "proxy socks internet"},
		{ID: "all-sessions", Group: group, Title: "All sessions", Description: "Closed ones and those shared with you too", Search: "terminal"},
		{ID: "environment-variables", Group: group, Title: "Environment variables", Description: "Encrypted, delivered to your machines", Search: "env secret"},
		{ID: "transfers", Group: group, Title: "Sent files", Description: "What arrived; cancel what has not", Search: "transfer status"},
		{ID: "inbox", Group: group, Title: "Team Inbox", Description: "Files teammates want to send you"},
		{ID: "team", Group: group, Title: "Teams", Description: "Members and invitations"},
		{ID: "doctor", Group: group, Title: "Diagnostics", Description: "What is wrong and how to fix it", Search: "doctor status problem broken"},
		{ID: "settings", Group: group, Title: "Settings", Description: "Account, workspace, appearance, sync", Search: "login logout theme keys shortcuts"},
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

// tunnelHomeActions lists one tunnel's actions; Pause or Resume follows its state.
func tunnelHomeActions(paused bool) []selector.Item {
	return []selector.Item{
		{ID: "status", Title: "Status", Description: "Health, address and settings"},
		{ID: "route", Title: "Routes", Description: "Where traffic goes"},
		{ID: "domain", Title: "Domains", Description: "Hostnames, DNS and certificates"},
		{ID: "logs", Title: "Activity", Description: "Recent tunnel events"},
		tunnelToggleItem(paused),
		{ID: "delete", Title: "Delete tunnel", Description: "Remove it; your DNS records stay"},
	}
}

func tunnelToggleItem(paused bool) selector.Item {
	if paused {
		return selector.Item{ID: "resume", Title: "Resume", Description: "Serve its routes again"}
	}
	return selector.Item{ID: "pause", Title: "Pause", Description: "Stop new traffic; keep its settings"}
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
	if len(args) == 1 && (args[0] == "config" || args[0] == "env" || args[0] == "session" || args[0] == "machine" || args[0] == "daemon") {
		return true
	}
	switch args[0] {
	case "new", "connect", "ssh", "scp", "sftp", "rsync", "exec", "access", "auth", "setup", "pair", "uninstall":
		return true
	}
	if args[0] == "tunnel" && len(args) > 1 {
		if _, err := parseTemporaryTarget(args[1]); err == nil {
			return true
		}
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
		if arg == "--watch" || arg == "--follow" || arg == "attach" || arg == "login" {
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

// runHomeCapture runs one pb command and returns what it printed. It runs behind the loading page
// with no input, so it can never wait for an answer nobody sees; only a command run by
// runConfirmingHomeResult keeps the terminal, to ask its question there.
func runHomeCapture(parent *cobra.Command, args []string) (string, error) {
	output := &homeOutput{}
	run := func(ctx context.Context, input io.Reader, diagnostics io.Writer) error {
		return runHomeChild(ctx, parent, args, input, output, diagnostics)
	}
	var err error
	if parent.Context().Value(homeInteractiveConfirmation{}) == true {
		restore := selector.SuspendScreen(parent.ErrOrStderr())
		err = run(parent.Context(), parent.InOrStdin(), parent.ErrOrStderr())
		restore()
	} else {
		err = homeLoading(parent, "Paperboat", homeProgress(args), func(ctx context.Context) error { return run(ctx, strings.NewReader(""), io.Discard) })
	}
	return strings.TrimSpace(output.String()), err
}

// runHomeChild runs one pb command with the connection settings of the command that opened the menu.
func runHomeChild(ctx context.Context, parent *cobra.Command, args []string, input io.Reader, output, diagnostics io.Writer) error {
	child := homeDependenciesOf(ctx).newRoot()
	child.SetIn(input)
	child.SetOut(output)
	child.SetErr(diagnostics)
	resolved, childCtx, err := preparePreferences(child, interactiveArgs(parent, args), ctx)
	if err != nil {
		return err
	}
	child.SetArgs(resolved)
	return child.ExecuteContext(childCtx)
}

// homeProgress names what a command run from a menu is doing, when it takes long enough to show.
func homeProgress(args []string) string {
	if args[0] == "tunnel" && (args[1] == "create" || interactiveStreaming(args)) {
		return "Making the link"
	}
	return "Running pb " + strings.Join(args[:min(2, len(args))], " ")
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
	if displayErr := showHomeText(command, "That didn't work", homeFailureMessage(command, err)); displayErr != nil {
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
	notice         string
	copy           func(string) string // puts text on the clipboard and says so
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
		if msg.String() == "c" && m.copy != nil {
			m.notice = m.copy(m.content)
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
	footer := selector.Footer(m.width, scroll, page, selector.Hint("c", "copy", "c"), leave)
	if m.notice != "" {
		footer = m.notice
	}
	rendered := title + "\n\n" + m.view.View() + "\n" + ansi.Truncate(footer, m.width, "…")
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
	result, err := selector.RunScreen(os.Stdin, command.ErrOrStderr(), homeTextModel{ctx: command.Context(), title: title, content: content, view: view, width: 80, height: 24, copy: func(text string) string {
		if homeDependenciesOf(command.Context()).copy(command.ErrOrStderr(), text) {
			return "Copied."
		}
		return "Sent to your terminal's clipboard."
	}}, tea.WithContext(command.Context()))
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
		title := map[string]string{"route": "Routes", "domain": "Domains"}[kind]
		empty := map[string]string{"route": "No routes yet. Add one with pb tunnel route add.", "domain": "No domains yet. Add your own with pb tunnel domain add."}[kind]
		_, err := homeLoad(command, title, "Loading "+strings.ToLower(title), func(ctx context.Context) (struct{}, error) {
			items = items[:0]
			switch kind {
			case "route":
				page, err := client.ListTunnelRoutesV1(ctx, tunnelID, cursor, 100)
				if err != nil {
					return struct{}{}, err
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
					return struct{}{}, err
				}
				next = page.NextCursor
				for _, item := range page.Items {
					description := item.State + " · certificate " + tunnelCertificateText(item)
					items = append(items, selector.Item{ID: item.ID, Title: item.Hostname, Description: description})
					details[item.ID] = description + "\nDNS target: " + item.DNS.Target + "\nID: " + item.ID
				}
			}
			return struct{}{}, nil
		})
		if err != nil {
			return err
		}
		keys := []selector.Key{{Key: "ctrl+r", Action: "refresh", Desc: "refresh"}}
		if next != "" {
			keys = append(keys, selector.Key{Key: "right", Action: "next", Desc: "next page"})
		}
		if len(history) > 0 {
			keys = append(keys, selector.Key{Key: "left", Action: "previous", Desc: "previous page"})
		}
		if len(items) == 1 && len(keys) == 1 { // the list would say no more than its only row's details
			return showHomeText(command, items[0].Title, details[items[0].ID])
		}
		selection, err := homeDependenciesOf(command.Context()).menu(selector.Options{Context: command.Context(), Title: title, Items: items, Empty: empty, Select: "details", Keys: keys, Stdin: os.Stdin, Output: command.ErrOrStderr()})
		if err != nil {
			return err
		}
		switch selection.Action {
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
			if err := showHomeText(command, selection.Item.Title, details[selection.Item.ID]); err != nil {
				return err
			}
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
