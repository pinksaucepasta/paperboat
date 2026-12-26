// Package prompt provides focused Bubble Tea inputs for interactive workflows.
package prompt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

var ErrCanceled = errors.New("input canceled")

// ErrInterrupted is ErrCanceled by Ctrl+C.
var ErrInterrupted = fmt.Errorf("%w: interrupted", ErrCanceled)

type TextOptions struct {
	Context     context.Context
	Title       string
	Header      string // dimmed lines above the title
	Description string
	Back        string // what Esc does, for the footer; Ctrl+C then gives ErrInterrupted
	Placeholder string
	Initial     string
	Stdin       *os.File
	Output      io.Writer
	Validate    func(string) error
	Problem     string // what was wrong with the last answer
}

type textModel struct {
	options     TextOptions
	input       textinput.Model
	value       string
	err         error
	confirmed   bool
	canceled    bool
	interrupted bool
	width       int
}

func Text(options TextOptions) (string, error) {
	if options.Stdin == nil {
		options.Stdin = os.Stdin
	}
	if err := selector.RequireTerminal(options.Stdin); err != nil {
		return "", err
	}
	if err := canceledBeforeRun(options.Context, "could not read your input; run this in an interactive terminal"); err != nil {
		return "", err
	}
	if options.Output == nil {
		options.Output = os.Stderr
	}
	options.Title = selector.SanitizeText(options.Title)
	options.Description = selector.SanitizeText(options.Description)
	options.Placeholder = selector.SanitizeText(options.Placeholder)
	options.Initial = selector.SanitizeText(options.Initial)
	input := textinput.New()
	input.Placeholder = options.Placeholder
	configureInputStyles(&input, options.Context)
	input.SetValue(options.Initial)
	input.Focus()
	model := textModel{options: options, input: input, width: 80}
	if options.Problem != "" {
		model.err = errors.New(options.Problem)
	}
	var programOptions []tea.ProgramOption
	if options.Context != nil {
		programOptions = append(programOptions, tea.WithContext(options.Context))
	}
	final, err := selector.RunScreen(options.Stdin, options.Output, model, programOptions...)
	if err != nil {
		return "", runFailure(options.Context, err, "could not read your input; run this in an interactive terminal")
	}
	result := final.(textModel)
	if result.interrupted {
		return "", ErrInterrupted
	}
	if result.canceled || !result.confirmed {
		return "", ErrCanceled
	}
	return result.value, nil
}

func (m textModel) Init() tea.Cmd { return tea.Batch(selector.RequestBackground(), textinput.Blink) }

func (m textModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	var command tea.Cmd
	switch message := message.(type) {
	case tea.BackgroundColorMsg:
		selector.ObserveBackground(message)
		configureInputStyles(&m.input, m.options.Context)
	case tea.WindowSizeMsg:
		m.width = promptWidth(message.Width)
		m.input.SetWidth(promptInputWidth(m.width))
	case tea.KeyPressMsg:
		key := message.String()
		m.interrupted = key == "ctrl+c"
		if m.interrupted || selector.KeyMatches(m.options.Context, "back", key) {
			m.canceled = true
			return m, tea.Quit
		}
		if selector.KeyMatches(m.options.Context, "select", key) {
			value := strings.TrimSpace(selector.SanitizeText(m.input.Value()))
			if m.options.Validate != nil {
				if err := m.options.Validate(value); err != nil {
					m.err = err
					return m, nil
				}
			}
			m.err = nil
			m.value, m.confirmed = value, true
			return m, tea.Quit
		}
	}
	previous := m.input.Value()
	m.input, command = m.input.Update(message)
	if value := selector.SanitizeText(m.input.Value()); value != m.input.Value() {
		m.input.SetValue(value)
	}
	if m.input.Value() != previous {
		m.err = nil
	}
	return m, command
}

func (m textModel) View() tea.View { return selector.NewView(m.options.Context, m.render()) }

func (m textModel) render() string {
	width := promptWidth(m.width)
	styles := promptStyles(m.options.Context)
	input := m.input
	input.SetWidth(promptInputWidth(width))
	input.Placeholder = selector.SanitizeText(input.Placeholder)
	input.SetValue(selector.SanitizeText(input.Value()))
	title := styles.title.Render(promptLine(m.options.Title, width))
	lines := append(promptHeader(styles.help, m.options.Header, width), title)
	if !selector.Compact(m.options.Context) {
		lines = append(lines, promptText(styles.help, m.options.Description, width)...)
	}
	lines = append(lines, "", promptInputView(input.View(), width))
	if m.err != nil {
		lines = append(append(lines, ""), promptText(styles.err, m.err.Error(), width)...)
	}
	lines = append(lines, "", styles.help.Render(promptLine(promptFooter(m.options.Context, width, "continue", m.options.Back), width)))
	return strings.Join(lines, "\n")
}
