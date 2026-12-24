// Package selector provides Paperboat's shared interactive list selection UI.
package selector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/term"
	"github.com/pinksaucepasta/paperboat/shared/tuilook"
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
		holdKeys()
		writeScreen(output, enterAlternateScreen)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if persistentScreen.Add(-1) == 0 {
				writeScreen(output, leaveAlternateScreen)
				releaseKeys()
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
		releaseKeys()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if suspendedScreen.Add(-1) == 0 && persistentScreen.Load() > 0 {
				holdKeys()
				writeScreen(output, enterAlternateScreen)
			}
		})
	}
}

// The terminal neither echoes nor buffers keys while a Paperboat screen is open: one pressed between two menus is
// read by the next menu, instead of printed over the last one.
var heldKeys struct {
	sync.Mutex
	release func()
}

func holdKeys() {
	heldKeys.Lock()
	defer heldKeys.Unlock()
	if heldKeys.release == nil {
		heldKeys.release = HoldInput()
	}
}

func releaseKeys() {
	heldKeys.Lock()
	defer heldKeys.Unlock()
	if heldKeys.release != nil {
		heldKeys.release()
		heldKeys.release = nil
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

// RunScreen runs a full-screen control. On an open Paperboat screen its first frame replaces what is shown in one
// write, and its last frame stays until the next control draws: nothing blank or half drawn shows in between.
func RunScreen(input *os.File, output io.Writer, model tea.Model, options ...tea.ProgramOption) (tea.Model, error) {
	if output == nil {
		output = os.Stderr
	}
	programOutput := output
	if fenced, ok := output.(*selectorOutput); ok {
		if file, ok := fenced.Writer.(*os.File); ok && term.IsTerminal(file.Fd()) {
			programOutput = selectorTerminalOutput{selectorOutput: fenced, file: file}
		}
	}
	width, height := screenSize(output)
	model, _ = model.Update(tea.WindowSizeMsg{Width: width, Height: height})
	paint(output, model)
	final, err := tea.NewProgram(model, append([]tea.ProgramOption{tea.WithInput(input), tea.WithOutput(programOutput)}, options...)...).Run()
	if err == nil {
		paint(output, final)
	}
	return final, err
}

func screenSize(output io.Writer) (width, height int) {
	if fenced, ok := output.(*selectorOutput); ok {
		output = fenced.Writer
	}
	if file, ok := output.(interface{ Fd() uintptr }); ok {
		if width, height, err := term.GetSize(file.Fd()); err == nil && width > 0 && height > 0 {
			return width, height
		}
	}
	return 80, 24
}

// colorProfile is found once: it may ask tmux.
var colorProfile = sync.OnceValue(func() colorprofile.Profile { return colorprofile.Detect(os.Stderr, os.Environ()) })

// paint draws a control's frame over the open Paperboat screen in one synchronized write.
func paint(output io.Writer, model tea.Model) {
	if persistentScreen.Load() <= 0 || suspendedScreen.Load() > 0 {
		return
	}
	var frame bytes.Buffer
	colors := colorprofile.Writer{Forward: &frame, Profile: colorProfile()}
	_, _ = colors.WriteString("\x1b[2K" + strings.ReplaceAll(model.View().Content, "\n", "\r\n\x1b[2K"))
	// The last line may be full: \x1b[J from its end would wipe its last cell, so what is below goes first.
	below := fmt.Sprintf("\x1b[%d;1H\x1b[J", lipgloss.Height(model.View().Content)+1)
	if _, height := screenSize(output); lipgloss.Height(model.View().Content) >= height {
		below = ""
	}
	writeScreen(output, "\x1b[?2026h\x1b[?25l"+below+"\x1b[H"+frame.String()+"\x1b[m\x1b[H\x1b[?2026l")
}

// NewView wraps rendered content with the screen settings v1 passed as program
// options: cell-motion mouse (clicks, drags and wheel only), and the alternate screen unless a persistent
// screen is already active.
func NewView(ctx context.Context, content string) tea.View {
	view := tea.NewView(content)
	if tuilook.FromContext(ctx).Mouse != "off" {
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
	Row               bool // acts on the selected row: neither shown nor answered without one
}

type Options struct {
	Context context.Context
	// Refresh reloads the rows every RefreshEvery (5 s when zero); with RefreshNow also right away.
	Refresh      func(context.Context) ([]Item, error)
	RefreshEvery time.Duration // negative: only when RefreshNow says so
	RefreshNow   bool
	// FreshSubtitle, when set, is the subtitle after a refresh.
	FreshSubtitle func() string
	// Busy names what still runs behind the menu ("Looking for hosts"); it shows beside a spinner above the rows until it is empty.
	Busy         func() string
	Header       string
	ShortHeader  string // instead of Header on a terminal that is short or cannot show it
	HeaderAction string // what a click on the header does
	Title        string
	Subtitle     string
	Items        []Item
	Empty        string
	Stdin        *os.File
	Output       io.Writer
	Initial      string // text already in the filter
	Selected     string // ID of the row to start on
	Select       string // what Enter does, for the footer: "open"
	Back         string // what Esc does, for the footer: "quit"
	Keys         []Key
	// Typed returns rows for the typed text itself (a port, a path); they are listed before the matches.
	Typed func(string) []Item
	// Cycle changes a Cycles row by delta and returns the menu's new rows.
	Cycle func(id string, delta int) []Item
	// Refuse says what is wrong with the ticked rows when Enter is pressed; "" goes on.
	Refuse func() string
	// Problem is what was wrong with the last answer, shown until a key is pressed.
	Problem string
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
	options.Header, options.ShortHeader = sanitizeHeader(options.Header), sanitizeHeader(options.ShortHeader)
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
	final, runErr := RunScreen(options.Stdin, options.Output, model)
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
