// Package selector provides Paperboat's shared interactive list selection UI.
package selector

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
)

var ErrCanceled = errors.New("selection canceled")
var ErrInterrupted = errors.New("selection interrupted")
var ErrNotTerminal = errors.New("interactive terminal required")

var persistentScreen atomic.Int32
var suspendedScreen atomic.Int32

const enterAlternateScreen = "\x1b[?1049h\x1b[2J\x1b[H\x1b[?25l"
const leaveAlternateScreen = "\x1b[?25h\x1b[?1049l"

// BeginScreen keeps a hierarchy of selectors, prompts, and loading states on
// one alternate screen. The returned function must be called exactly once.
func BeginScreen(output io.Writer) func() {
	if output == nil {
		output = os.Stderr
	}
	if persistentScreen.Add(1) == 1 {
		backgroundAsked.Store(false)
		lastSelected.Clear()
		writeScreen(output, enterAlternateScreen)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if persistentScreen.Add(-1) == 0 {
				writeScreen(output, leaveAlternateScreen)
			}
		})
	}
}

// SuspendScreen temporarily returns the terminal to its normal screen while
// keeping the Paperboat screen owned by the caller. This is useful when a
// nested action needs to run a regular terminal command. The returned restore
// function is safe to call more than once.
func SuspendScreen(output io.Writer) func() {
	if output == nil {
		output = os.Stderr
	}
	if persistentScreen.Load() <= 0 {
		return func() {}
	}
	if suspendedScreen.Add(1) == 1 {
		writeScreen(output, leaveAlternateScreen)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if suspendedScreen.Add(-1) == 0 && persistentScreen.Load() > 0 {
				writeScreen(output, enterAlternateScreen)
			}
		})
	}
}

// RequireTerminal rejects redirected input before Bubble Tea can try to
// recover a controlling /dev/tty or wait forever on a non-interactive stream.
func RequireTerminal(input *os.File) error {
	if input == nil || !term.IsTerminal(input.Fd()) {
		return ErrNotTerminal
	}
	return nil
}

// ProgramOptions makes other Bubble Tea controls participate in the active
// Paperboat screen instead of briefly restoring the normal terminal.
func ProgramOptions(input *os.File, output io.Writer) []tea.ProgramOption {
	if output == nil {
		output = os.Stderr
	}
	programOutput := output
	if fenced, ok := output.(*selectorOutput); ok {
		if file, ok := fenced.Writer.(*os.File); ok && term.IsTerminal(file.Fd()) {
			programOutput = selectorTerminalOutput{selectorOutput: fenced, file: file}
		}
	}
	options := []tea.ProgramOption{tea.WithInput(input), tea.WithOutput(programOutput)}
	if persistentScreen.Load() > 0 && suspendedScreen.Load() == 0 {
		writeScreen(output, "\x1b[2J\x1b[H")
	}
	return options
}

// NewView wraps rendered content with the screen settings v1 passed as program
// options: cell-motion mouse (clicks, drags and wheel only), and the alternate screen unless a persistent
// screen is already active.
func NewView(ctx context.Context, content string) tea.View {
	view := tea.NewView(content)
	if preferences.FromContext(ctx).TUI.Mouse != "off" {
		view.MouseMode = tea.MouseModeCellMotion
	}
	view.AltScreen = persistentScreen.Load() == 0 || suspendedScreen.Load() > 0
	return view
}

func ScreenActive() bool { return persistentScreen.Load() > 0 }

// Key is one extra key of a menu: what it returns as Result.Action, and how the footer and the
// key list name it.
type Key struct {
	Key, Action, Desc string
}

type Options struct {
	Context context.Context
	// Refresh reloads the rows every RefreshEvery (5 s when zero); with RefreshNow also right away.
	Refresh       func(context.Context) ([]Item, error)
	RefreshEvery  time.Duration
	RefreshNow    bool
	Header        string
	Title         string
	Subtitle      string
	Items         []Item
	Empty         string
	Stdin         *os.File
	Output        io.Writer
	Initial       string // text already in the filter
	Selected      string // ID of the row to start on
	Select        string // what Enter does, for the footer: "open"
	Back          string // what Esc does, for the footer: "quit"
	Keys          []Key
	HeaderActions map[int]string
	// Typed returns rows for the typed text itself (a port, a path); they are listed before the matches.
	Typed func(string) []Item
	// Cycle changes a Cycles row by delta and returns the menu's new rows.
	Cycle func(id string, delta int) []Item
}

type Result struct {
	Item   Item
	Action string
}

func Choose(options Options) (selected Item, err error) {
	result, err := ChooseWithAction(options)
	return result.Item, err
}

func ChooseWithAction(options Options) (selection Result, err error) {
	if options.Stdin == nil {
		options.Stdin = os.Stdin
	}
	if err := RequireTerminal(options.Stdin); err != nil {
		return Result{}, err
	}
	options.Header = sanitizeHeader(options.Header)
	options.Title = SanitizeText(options.Title)
	options.Subtitle = SanitizeText(options.Subtitle)
	options.Empty = SanitizeText(options.Empty)
	options.Initial = SanitizeText(options.Initial)
	if options.Output == nil {
		options.Output = os.Stderr
	}
	output := &selectorOutput{Writer: options.Output}
	options.Output = output
	defer func() {
		if outputErr := output.failure(); outputErr != nil {
			selection = Result{}
			err = selectorFailure{cause: errors.Join(err, outputErr)}
		}
	}()
	model := newChooser(options)
	model.notice = takeNotice()
	refreshParent := options.Context
	if refreshParent == nil {
		refreshParent = context.Background()
	}
	refreshContext, cancelRefresh := context.WithCancel(refreshParent)
	defer cancelRefresh()
	model.options.Context = refreshContext
	programOptions := ProgramOptions(options.Stdin, options.Output)
	program := tea.NewProgram(model, programOptions...)
	final, runErr := program.Run()
	if runErr != nil {
		return Result{}, programFailure(options.Context, runErr)
	}
	if options.Context != nil && options.Context.Err() != nil {
		return Result{}, programFailure(options.Context, options.Context.Err())
	}
	result := final.(chooserModel)
	if result.interrupted {
		return Result{}, ErrInterrupted
	}
	if result.canceled || !result.confirmed {
		rememberSelection(options.Title, "")
		return Result{}, ErrCanceled
	}
	rememberSelection(options.Title, result.selected.ID)
	return Result{Item: result.selected, Action: result.action}, nil
}

type loadDoneMsg struct{ err error }

type loadingModel struct {
	ctx           context.Context
	title, detail string
	work          func(context.Context) error
	cancel        context.CancelFunc
	done          bool
	interrupted   bool
	err           error
	spin          spinner.Model
	width, height int
}

func (m loadingModel) Init() tea.Cmd {
	return tea.Batch(RequestBackground(), func() tea.Msg { return loadDoneMsg{err: m.work(context.Background())} }, m.spin.Tick)
}

func (m loadingModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = viewWidth(message.Width), viewHeight(message.Height)
	case tea.BackgroundColorMsg:
		ObserveBackground(message)
	case tea.KeyPressMsg:
		if (message.String() == "ctrl+c" || KeyMatches(m.ctx, "back", message.String())) && !m.interrupted {
			m.interrupted = true
			m.cancel()
			m.detail = "Canceling"
			return m, nil
		}
	case loadDoneMsg:
		m.done, m.err = true, message.err
		return m, tea.Quit
	case spinner.TickMsg:
		var command tea.Cmd
		m.spin, command = m.spin.Update(message)
		return m, command
	}
	return m, nil
}

func (m loadingModel) View() tea.View { return NewView(m.ctx, m.render()) }

func (m loadingModel) render() string {
	lineWidth := viewWidth(m.width)
	height := viewHeight(m.height)
	styles := stylesForContext(m.ctx)
	boat := []string{"      ▄█▄", "  ▄▄▝▀▀▀▀▀▘▄▄", "   ▀███████▀"}
	lines := []string{styles.title.Render(truncateLine(SanitizeText(m.title), lineWidth)), ""}
	for _, line := range boat {
		lines = append(lines, truncateLine(line, lineWidth))
	}
	lines = append(lines, "", truncateLine("  "+m.spin.View()+" "+styles.subtitle.Render(SanitizeText(m.detail)), lineWidth))
	if height == 1 {
		return styles.help.Render(loadingFooter(m.ctx, lineWidth))
	}
	lines = lines[:min(len(lines), height-1)]
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	lines = append(lines, styles.help.Render(loadingFooter(m.ctx, lineWidth)))
	return strings.Join(lines, "\n")
}

// Loading runs work while an animated state remains visible in the current TUI.
// Work must honor cancellation and return after releasing its owned resources.
func Loading(ctx context.Context, title, detail string, input *os.File, output io.Writer, work func(context.Context) error) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if input == nil {
		input = os.Stdin
	}
	if output == nil {
		output = os.Stderr
	}
	fenced := &selectorOutput{Writer: output}
	output = fenced
	defer func() {
		if outputErr := fenced.failure(); outputErr != nil {
			err = selectorFailure{cause: errors.Join(err, outputErr)}
		}
	}()
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	workerDone := make(chan struct{})
	var workerErr error
	go func() { defer close(workerDone); workerErr = loadingWork(workCtx, work) }()
	// Work that is done at once shows no loading screen, so quick steps do not flash.
	if !finishesWithin(workerDone, loadingGrace) {
		return runLoading(ctx, title, detail, input, output, workCtx, cancel, workerDone, &workerErr)
	}
	if ctx.Err() != nil {
		return programFailure(ctx, errors.Join(ctx.Err(), workerErr))
	}
	if workerErr != nil {
		return selectorFailure{cause: workerErr}
	}
	return nil
}

// loadingGrace is how long work runs before its loading screen appears.
const loadingGrace = 120 * time.Millisecond

func finishesWithin(done <-chan struct{}, limit time.Duration) bool {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func runLoading(ctx context.Context, title, detail string, input *os.File, output io.Writer, workCtx context.Context, cancel context.CancelFunc, workerDone <-chan struct{}, workerErr *error) error {
	model := loadingModel{spin: spinner.New(spinner.WithSpinner(tuiSpinner()), spinner.WithStyle(stylesForContext(ctx).accent)), ctx: ctx, title: title, detail: detail, width: 80, height: 24, cancel: cancel, work: func(context.Context) error { <-workerDone; return *workerErr }}
	programOptions := ProgramOptions(input, output)
	if ScreenActive() {
		writeScreen(output, model.render()+"\x1b[H")
	}
	final, runErr := tea.NewProgram(model, programOptions...).Run()
	cancel()
	<-workerDone
	if runErr != nil {
		return programFailure(ctx, errors.Join(runErr, *workerErr))
	}
	if ctx.Err() != nil {
		return programFailure(ctx, errors.Join(ctx.Err(), *workerErr))
	}
	result := final.(loadingModel)
	if result.interrupted {
		cause := context.Cause(workCtx)
		if *workerErr == nil || (cancellationOnly(*workerErr, context.Canceled, false) && cancellationOnly(cause, context.Canceled, false)) {
			return ErrCanceled
		}
		return selectorFailure{cause: errors.Join(ErrCanceled, *workerErr, cause)}
	}
	if result.err != nil {
		return selectorFailure{cause: result.err}
	}
	return nil
}
