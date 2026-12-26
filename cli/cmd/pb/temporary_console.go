package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/clip"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func temporaryInteractiveTerminal(command *cobra.Command) bool {
	input, ok := command.InOrStdin().(*os.File)
	output, outOK := command.OutOrStdout().(*os.File)
	return ok && outOK && term.IsTerminal(int(input.Fd())) && term.IsTerminal(int(output.Fd()))
}

type temporaryConsoleResult struct {
	action, output string
	err            error
}
type temporaryConsoleStatus struct {
	lease api.TunnelLease
	err   error
}
type temporaryConsoleEnded struct{ err error }
type temporaryConsoleTick struct{}
type temporaryConsoleFailureClass struct {
	cause, errorType, stage, code, outcome string
	errno, httpStatus                      int
}
type temporaryConsoleModel struct {
	ctx           context.Context
	lease         tunnellease.Lease
	target        tunnellease.LeaseTarget
	visibility    string
	domains       []string
	status        string
	pollError     string
	polls         int // status polls applied; part of layoutKey (domain rows change the content)
	lastPollFault *temporaryConsoleFailureClass
	pollObserved  bool
	domainStatus  []api.TunnelDomain
	browserGate   string // the Free plan's browser sign-in line, from the server's effective_access
	view          viewport.Model
	width, height int
	input         textinput.Model
	prompt        string
	busy          bool
	stopped       bool
	outcome       temporaryConsoleResult
	perform       func(string, string) tea.Cmd
	poll          func() tea.Msg
	ended         <-chan error
}

func (m temporaryConsoleModel) Init() tea.Cmd {
	return tea.Batch(selector.RequestBackground(), m.poll, func() tea.Msg { return temporaryConsoleEnded{<-m.ended} })
}

// layoutKey holds everything the viewport content and the header/footer height
// depend on; scrolling, mouse and tick messages leave it unchanged.
type temporaryConsoleLayoutKey struct {
	width, height, polls             int
	state, status, pollError, prompt string
}

func (m temporaryConsoleModel) layoutKey() temporaryConsoleLayoutKey {
	return temporaryConsoleLayoutKey{m.width, m.height, m.polls, m.lease.State, m.status, m.pollError, m.prompt}
}

// Update lays the viewport out only when something it shows changed, so a mouse move
// or a tick never re-wraps the whole body; View never mutates the model.
func (m temporaryConsoleModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	before := m.layoutKey()
	next, cmd := m.update(msg)
	if updated, ok := next.(temporaryConsoleModel); ok && updated.width > 0 && updated.layoutKey() != before {
		updated.prepareViewport()
		next = updated
	}
	return next, cmd
}

func (m temporaryConsoleModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.BackgroundColorMsg:
		selector.ObserveBackground(v)
		return m, nil
	case tea.WindowSizeMsg:
		if m.view.Width() == 0 {
			m.view = viewport.New(viewport.WithWidth(max(1, v.Width)), viewport.WithHeight(max(1, v.Height-1)))
		}
		m.width, m.height = max(1, v.Width), max(1, v.Height)
		m.view.SetWidth(m.width)
		m.view.SetHeight(max(1, m.height-1))
		m.input.SetWidth(max(1, m.width-4))
		return m, nil
	case temporaryConsoleEnded:
		m.stopped = true
		m.outcome.err = v.err
		return m, tea.Quit
	case temporaryConsoleStatus:
		if v.err != nil {
			fault, reportable := temporaryConsoleFault(m.ctx, "control_request", "control_request_failed", v.err)
			class := temporaryConsoleFailureClass{cause: fault.Cause, errorType: fault.ErrorType, stage: fault.Stage, code: fault.Code, outcome: fault.Outcome, errno: fault.Errno, httpStatus: fault.HTTPStatus}
			changed := m.lastPollFault == nil || *m.lastPollFault != class
			if changed {
				m.lastPollFault = &class
				m.pollObserved = false
			}
			if reportable && errorreport.HTTPAttemptObserved(v.err) {
				m.pollObserved = true
			} else if reportable && changed {
				fault = errorreport.Current().ObserveFailure(m.ctx, "paperboat-cli", "tunnel", "control_request", "control_request_failed", v.err)
				m.pollObserved = true
			}
			m.pollError = temporaryConsoleFailureText("Status unavailable: "+userFacingError(v.err), fault, m.pollObserved)
		} else {

			m.polls++
			m.lease.State = v.lease.State
			m.pollError = ""
			m.domainStatus = v.lease.Domains
			m.browserGate = api.FreeBrowserGateLine(v.lease.EffectiveAccess, v.lease.UpgradeURL)
			m.lastPollFault = nil
			m.pollObserved = false
		}
		return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return temporaryConsoleTick{} })
	case temporaryConsoleTick:
		return m, m.poll
	case temporaryConsoleResult:
		m.busy = false
		if v.err != nil {
			fault, reportable := temporaryConsoleFault(m.ctx, "command", "command_failed", v.err)
			observed := false
			if reportable && errorreport.HTTPAttemptObserved(v.err) {
				observed = true
			} else if reportable {
				fault = errorreport.Current().ObserveFailure(m.ctx, "paperboat-cli", "tunnel", "command", "command_failed", v.err)
				observed = true
			}
			m.status = temporaryConsoleFailureText(userFacingError(v.err), fault, observed)
			return m, nil
		}
		if v.action == "copy" {
			m.status = v.output
			return m, nil
		}
		if v.action == "open" {
			m.status = "Opened in your browser."
			return m, nil
		}
		m.outcome = v
		return m, tea.Quit
	case tea.PasteMsg:
		if m.prompt == "" || m.busy {
			return m, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(v)
		return m, cmd
	case tea.KeyPressMsg:
		pressed := v.String()
		if pressed == "ctrl+c" {
			return m, tea.Quit
		}
		if m.busy {
			if pressed == "esc" {
				return m, tea.Quit
			}
			return m, nil
		}
		if m.prompt != "" {
			if pressed == "esc" {
				m.prompt = ""
				return m, nil
			}
			if pressed == "enter" {
				value := strings.TrimSpace(m.input.Value())
				if value == "" {
					return m, nil
				}
				action := m.prompt
				m.prompt = ""
				m.busy = true
				m.status = "Working… Ctrl+C to cancel."
				return m, m.perform(action, value)
			}
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(v)
			return m, cmd
		}
		open, background, tunnel, stop, leave := m.bindings()
		switch {
		case v.String() == temporaryConsoleCopy:
			m.busy = true
			return m, m.perform("copy", "")
		case key.Matches(v, stop, leave):
			return m, tea.Quit
		case key.Matches(v, open):
			m.busy = true
			return m, m.perform("open", "")
		case key.Matches(v, background):
			m.prompt = "background"
			m.input.SetValue("30m")
			m.input.Focus()
			return m, textinput.Blink
		case key.Matches(v, tunnel):
			m.prompt = "tunnel"
			m.input.SetValue(permanentName(m.lease.Endpoint))
			m.input.Focus()
			return m, textinput.Blink
		}
	}
	var cmd tea.Cmd
	m.view, cmd = m.view.Update(msg)
	return m, cmd
}
func (m temporaryConsoleModel) panelsContent() string {
	lifetime := lifetimeLabel(lifetimeStopped)
	if m.lease.UserDeadline != nil && time.Until(*m.lease.UserDeadline) < temporaryUntilStoppedTTL-24*time.Hour {
		lifetime = "Until " + m.lease.UserDeadline.Local().Format(time.RFC1123)
	}
	ui := preferences.FromContext(m.ctx).TUI
	panels := ui.TunnelPanels
	if panels == nil {
		panels = []string{"target", "access", "expiry", "domains"}
	}
	var b strings.Builder
	for _, panel := range panels {
		switch panel {
		case "target":
			fmt.Fprintf(&b, "  Target            %s://%s\n", m.target.Scheme, m.target.Address)
		case "access":
			fmt.Fprintf(&b, "  Who can open it   %s\n", accessLabel(m.visibility))
		case "expiry":
			fmt.Fprintf(&b, "  How long          %s\n", lifetime)
		case "domains":
			for _, domain := range m.domainStatus {
				_ = writeTemporaryDomainStatus(&b, domain)
			}
			if len(m.domains) > 0 && len(m.domainStatus) == 0 {
				fmt.Fprintf(&b, "  Domains           %s (checking…)\n", strings.Join(m.domains, ", "))
			}
		}
	}

	return temporaryConsoleText(b.String())
}

// state says how the tunnel is doing. Nothing but the plan pauses a temporary one.
func (m temporaryConsoleModel) state() string {
	if m.lease.State == "paused" {
		return pausedByPlan
	}
	return m.lease.State
}

func (m temporaryConsoleModel) content() string {
	ui := preferences.FromContext(m.ctx).TUI
	var b strings.Builder
	fmt.Fprintf(&b, "\n  PAPERBOAT TUNNEL\n\n  %s\n\n  Status            %s\n", m.lease.Endpoint, m.state())
	b.WriteString(m.panelsContent())
	b.WriteByte('\n')
	if m.browserGate != "" {
		fmt.Fprintf(&b, "  %s\n\n", m.browserGate)
	}
	if m.pollError != "" {
		fmt.Fprintf(&b, "  %s\n\n", m.pollError)
	}
	if m.prompt == "background" {
		fmt.Fprintf(&b, "  Keep running for (maximum 24h): %s\n  Stops when Paperboat stops on this machine.\n", m.input.View())
	}
	if m.prompt == "tunnel" {
		fmt.Fprintf(&b, "  Name: %s\n  Keeps this link without a time limit, also after a restart.\n", m.input.View())
	}
	if m.status != "" {
		fmt.Fprintf(&b, "  %s\n\n", m.status)
	}
	keys := temporaryConsoleKeys(m.ctx)
	fmt.Fprintf(&b, "  c copy link   %s open browser   %s keep in background   %s make permanent   %s stop\n  Runs in this terminal: Esc / Ctrl+C ends it.\n", keys["tunnel_open"], keys["tunnel_background"], keys["tunnel_permanent"], keys["tunnel_stop"])
	content := temporaryConsoleText(b.String())
	if ui.Density == "compact" {
		content = strings.TrimLeft(strings.ReplaceAll(content, "\n\n", "\n"), "\n")
	}
	return content
}

func temporaryConsoleFault(ctx context.Context, stage, code string, err error) (errorreport.Fault, bool) {
	fault := errorreport.ProjectFault(ctx, "paperboat-cli", "tunnel", stage, code, err)
	kind := classifyCommandFailure(err).kind
	switch kind {
	case commandCanceled, commandInteractiveCanceled, commandUsage, commandRejected:
		return fault, false
	}
	return fault, true
}

func temporaryConsoleFailureText(message string, fault errorreport.Fault, observed bool) string {
	if observed && !fault.ExpectedOnly && supportref.Valid(fault.SupportReference) {
		return message + " Support reference: " + fault.SupportReference + "."
	}
	return message
}

// temporaryConsoleCopy copies the link; the other keys can be changed in Settings.
const temporaryConsoleCopy = "c"

func temporaryConsoleKeys(ctx context.Context) map[string]string {
	keys := map[string]string{"tunnel_open": "o", "tunnel_background": "b", "tunnel_permanent": "t", "tunnel_stop": "s"}
	for action, key := range preferences.FromContext(ctx).TUI.Keys {
		if _, ok := keys[action]; ok && key != "" {
			keys[action] = key
		}
	}
	return keys
}

// bindings are the console's keys: Update matches them and the footer is drawn from them.
func (m temporaryConsoleModel) bindings() (open, background, tunnel, stop, leave key.Binding) {
	keys := temporaryConsoleKeys(m.ctx)
	bind := func(action, desc string) key.Binding { return selector.Hint(keys[action], desc, keys[action]) }
	return bind("tunnel_open", "open"), bind("tunnel_background", "background"), bind("tunnel_permanent", "make permanent"), bind("tunnel_stop", "stop"), selector.Leave(m.ctx, "stop")
}

func (m temporaryConsoleModel) frame() ([]string, []string) {
	header := []string{"PAPERBOAT TUNNEL", m.lease.Endpoint, "Status  " + m.state()}
	footer := []string{}
	if m.browserGate != "" {
		footer = append(footer, m.browserGate)
	}
	if m.pollError != "" {
		footer = append(footer, m.pollError)
	}
	if m.status != "" {
		footer = append(footer, m.status)
	}
	if m.prompt == "background" {
		footer = append(footer, "Keep running for (max 24h): "+m.input.View(), "Kept by Paperboat until expiry; stops if Paperboat stops on this machine.")
	}
	if m.prompt == "tunnel" {
		footer = append(footer, "Name: "+m.input.View(), "Keeps this link without a time limit, also after a restart.")
	}
	open, background, tunnel, stop, leave := m.bindings()
	actions := selector.Footer(0, selector.Hint(temporaryConsoleCopy, "copy link", temporaryConsoleCopy), open, background, tunnel, stop)
	footer = append(footer, strings.Split(ansi.Wrap(actions, max(1, m.width), ""), "\n")...)
	footer = append(footer, selector.Footer(m.width, leave, selector.Move(m.ctx, "scroll"), selector.Hint("PgUp/PgDn", "page", "pgup", "pgdown")))
	for i := range header {
		header[i] = ansi.Truncate(temporaryConsoleLine(header[i]), m.width, "…")
	}
	for i := range footer {
		footer[i] = ansi.Truncate(temporaryConsoleLine(footer[i]), m.width, "…")
	}
	// Tiny terminals prioritize the status and safety control over optional data.
	if len(header)+len(footer) > m.height {
		if m.height <= 1 {
			return nil, []string{ansi.Truncate("Esc/Ctrl+C stop", m.width, "…")}
		}
		if len(footer) >= m.height {
			footer = footer[len(footer)-m.height+1:]
		}
		header = header[:min(len(header), m.height-len(footer))]
	}
	return header, footer
}
func (m *temporaryConsoleModel) prepareViewport() {
	header, footer := m.frame()
	m.view.SetWidth(m.width)
	m.view.SetHeight(max(0, m.height-len(header)-len(footer)))
	content := m.panelsContent()
	if m.status != "" {
		content += "\n" + temporaryConsoleText(m.status) + "\n"
	}
	if m.pollError != "" {
		content += "\n" + temporaryConsoleText(m.pollError) + "\n"
	}
	if preferences.FromContext(m.ctx).TUI.Density != "compact" {
		content = "\n" + content
	}
	m.view.SetContent(ansi.Hardwrap(content, m.width, true))
}
func (m temporaryConsoleModel) View() tea.View { return tea.NewView(m.render()) }
func (m temporaryConsoleModel) render() string {
	if m.width == 0 {
		return m.content()
	}
	header, footer := m.frame()
	if len(header) > 0 && header[0] == "PAPERBOAT TUNNEL" {
		header[0] = selector.TitleStyle(m.ctx).Render(header[0])
	}
	for i := range footer {
		footer[i] = selector.HelpStyle(m.ctx).Render(footer[i])
	}
	lines := append([]string{}, header...)
	if m.view.Height() > 0 {
		lines = append(lines, m.view.View())
	}
	lines = append(lines, footer...)
	return strings.Join(lines, "\n")
}

func temporaryConsoleLine(value string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(temporaryConsoleText(value))
}

func temporaryConsoleText(value string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, ansi.Strip(value))
}

func runTemporaryConsole(command *cobra.Command, lease tunnellease.Lease, target tunnellease.LeaseTarget, visibility string, domains []string, client *api.Client, ended <-chan error, background func(context.Context, time.Duration) (time.Time, error)) (temporaryConsoleResult, error) {
	ctx, cancel := context.WithCancel(command.Context())
	var workers sync.WaitGroup
	var lastAction temporaryConsoleResult
	defer func() { cancel(); workers.Wait() }()
	perform := func(action, value string) tea.Cmd {
		// Launch tracked work now; cancellation cannot discard a pending command.
		workers.Add(1)
		resultCh := make(chan temporaryConsoleResult, 1)
		go func() {
			defer workers.Done()
			result := temporaryConsoleResult{action: action}
			switch action {
			case "copy":
				result.output = "Link copied."
				if !clip.Copy(command.OutOrStdout(), lease.Endpoint) {
					result.output = "Link sent to your terminal's clipboard."
				}
			case "open":
				result.err = hostDependenciesOf(ctx).openBrowser(lease.Endpoint)
			case "background":
				ttl, err := time.ParseDuration(value)
				if err != nil || ttl <= 0 || ttl > temporaryMaximumTTL {
					result.err = errors.New("Enter a positive duration up to 24h, for example 30m or 2h.")
					break
				}
				deadline, err := background(ctx, ttl)
				result.err = err
				if err == nil {
					result.output = fmt.Sprintf("Runs in the background until %s: %s\nStop with: pb tunnel delete %s\n", deadline.Local().Format(time.RFC1123), lease.Endpoint, lease.ID)
				}
			case "tunnel":
				var out api.TunnelMutation
				if result.err = validateTunnelCreateName(value); result.err != nil {
					result.err = localArgumentError(result.err.Error())
				} else if out, result.err = makeTunnelPermanent(ctx, command, lease.ID, value); result.err == nil {
					result.output = permanentTunnelText(out.Tunnel) + "\n"
				}
			}
			lastAction = result
			resultCh <- result
		}()
		return func() tea.Msg {
			select {
			case result := <-resultCh:
				return result
			case <-ctx.Done():
				return nil
			}
		}
	}
	poll := func() tea.Msg {
		pollCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		value, err := client.GetTunnelLease(pollCtx, lease.ID)
		if errors.Is(err, tunnelv1.ErrNotLeased) {
			return nil // made permanent elsewhere: the command ends and says so
		}
		return temporaryConsoleStatus{value, err}
	}
	input := textinput.New()
	input.CharLimit = 63
	model := temporaryConsoleModel{ctx: ctx, lease: lease, target: target, visibility: visibility, domains: domains, input: input, view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(23)), width: 80, height: 24, perform: perform, poll: poll, ended: ended}
	model.prepareViewport() // Update lays out only on changes; an unchanged 80x24 resize must not leave it empty
	result, err := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(command.InOrStdin()), tea.WithOutput(command.OutOrStdout())).Run()
	cancel()
	workers.Wait()
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		return temporaryConsoleResult{}, err
	}
	if final, ok := result.(temporaryConsoleModel); ok {
		// Cancellation cannot hide a durable resource created just before exit.
		if final.outcome.action == "" && (lastAction.action == "tunnel" || final.stopped && lastAction.err != nil) {
			return lastAction, nil
		}
		return final.outcome, nil
	}
	return temporaryConsoleResult{}, err
}
