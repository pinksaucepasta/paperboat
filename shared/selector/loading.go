package selector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The loading page. A load is one or two requests one after the other, about 165 ms each on an open connection from
// India (measured 2026-12-22), so most are done before loadingDelay: the screen they were started from stays until
// then and no page shows. A page that did show stays for loadingMinimum, so it can be read
// and does not flash. After loadingLong it also counts the seconds.
const (
	loadingDelay   = 400 * time.Millisecond
	loadingMinimum = 500 * time.Millisecond
	loadingLong    = 5 * time.Second
)

// Boat is the Paperboat mark.
var Boat = []string{"      ▄█▄", "  ▄▄▝▀▀▀▀▀▘▄▄", "   ▀███████▀"}

type loadDoneMsg struct{ err error }
type loadingOver struct{}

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
	shown         time.Time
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
		if message.String() != "ctrl+c" && !KeyMatches(m.ctx, "back", message.String()) {
			return m, nil
		}
		if m.done { // the work is finished; only the page still shows
			return m, tea.Quit
		}
		if !m.interrupted {
			m.interrupted = true
			m.cancel()
			m.detail = "Canceling"
		}
	case loadDoneMsg:
		m.done, m.err = true, message.err
		if rest := loadingMinimum - time.Since(m.shown); rest > 0 && !m.interrupted {
			return m, tea.Tick(rest, func(time.Time) tea.Msg { return loadingOver{} })
		}
		return m, tea.Quit
	case loadingOver:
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
	// What stands below the first line, such as a link to open elsewhere, is wrapped and never cut.
	first, below, _ := strings.Cut(m.detail, "\n")
	detail := SanitizeText(first)
	if waited := time.Since(m.shown); !m.shown.IsZero() && waited >= loadingLong && !m.interrupted {
		detail += fmt.Sprintf(" · still waiting, %d s", int(waited.Seconds()))
	}
	styles := stylesForContext(m.ctx)
	about := []string{"  " + m.spin.View() + " " + styles.subtitle.Render(detail)}
	if below != "" {
		for _, line := range strings.Split(ansi.Wrap(sanitizeHeader(below), max(1, viewWidth(m.width)-4), ""), "\n") {
			about = append(about, "  "+line)
		}
	}
	return boatPage(m.ctx, m.width, m.height, m.title, about, loadingFooter(m.ctx, viewWidth(m.width)))
}

// Brand is the boat with a line of text beside each of its lines, for the top of a home screen.
func Brand(details ...string) string {
	width := 0
	for _, line := range Boat {
		width = max(width, ansi.StringWidth(line))
	}
	lines := make([]string, len(Boat))
	for index, line := range Boat {
		lines[index] = line
		if index < len(details) && details[index] != "" {
			lines[index] += strings.Repeat(" ", width-ansi.StringWidth(line)+3) + details[index]
		}
	}
	return strings.Join(lines, "\n")
}

// boatPage is a title, the boat, some lines about what happens, and the keys.
func boatPage(ctx context.Context, width, height int, title string, about []string, footer string) string {
	width, height = viewWidth(width), viewHeight(height)
	styles := stylesForContext(ctx)
	if height == 1 {
		return styles.help.Render(footer)
	}
	lines := []string{styles.title.Render(truncateLine(SanitizeText(title), width)), ""}
	if UTF8Locale(os.Getenv) && height >= len(Boat)+len(about)+4 {
		lines = append(append(lines, Boat...), "")
	}
	lines = append(lines, about...)
	lines = lines[:min(len(lines), height-1)]
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	for index, line := range lines {
		lines[index] = truncateLine(line, width)
	}
	return strings.Join(append(lines, styles.help.Render(footer)), "\n")
}

// Loading runs work and shows the loading page while it takes longer than loadingDelay. Lines of detail after the first
// stand below the spinner.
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
	if !finishesWithin(workerDone, loadingDelay) {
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
	model := loadingModel{spin: spinner.New(spinner.WithSpinner(tuiSpinner()), spinner.WithStyle(stylesForContext(ctx).accent)), ctx: ctx, title: title, detail: detail, cancel: cancel, shown: time.Now(), work: func(context.Context) error { <-workerDone; return *workerErr }}
	final, runErr := RunScreen(input, output, model)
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

type loadFailedModel struct {
	ctx                context.Context
	title, reason      string
	width, height      int
	again, interrupted bool
}

func (m loadFailedModel) Init() tea.Cmd { return RequestBackground() }

func (m loadFailedModel) keys() (again, back key.Binding) {
	return Binding(m.ctx, "select", "try again"), Binding(m.ctx, "back", "back")
}

func (m loadFailedModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = viewWidth(message.Width), viewHeight(message.Height)
	case tea.BackgroundColorMsg:
		ObserveBackground(message)
	case tea.KeyPressMsg:
		again, back := m.keys()
		m.interrupted, m.again = message.String() == "ctrl+c", key.Matches(message, again)
		if m.interrupted || m.again || key.Matches(message, back) {
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m loadFailedModel) View() tea.View { return NewView(m.ctx, m.render()) }

func (m loadFailedModel) render() string {
	again, back := m.keys()
	var about []string
	for _, line := range strings.Split(ansi.Wrap(sanitizeHeader(m.reason), max(1, viewWidth(m.width)-4), ""), "\n") {
		about = append(about, "  "+line)
	}
	return boatPage(m.ctx, m.width, m.height, m.title, about, Footer(viewWidth(m.width), again, back))
}

// LoadFailed takes the place of the loading page when its work failed: it says why. A nil error means to try again;
// Esc is ErrCanceled.
func LoadFailed(ctx context.Context, title, reason string, input *os.File, output io.Writer) error {
	if err := RequireTerminal(input); err != nil {
		return err
	}
	final, err := RunScreen(input, &selectorOutput{Writer: output}, loadFailedModel{ctx: ctx, title: title, reason: reason})
	switch {
	case err != nil:
		return programFailure(ctx, err)
	case ctx.Err() != nil:
		return programFailure(ctx, ctx.Err())
	case final.(loadFailedModel).interrupted:
		return ErrInterrupted
	case !final.(loadFailedModel).again:
		return ErrCanceled
	}
	return nil
}
