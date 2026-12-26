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

// SecretOptions describes a hidden, raw single-line input. Unlike Text, Secret
// never trims the value and accepts an empty value after Enter.
type SecretOptions struct {
	Context     context.Context
	Title       string
	Header      string // dimmed lines above the title
	Description string
	Back        string // what Esc does, for the footer; Ctrl+C then gives ErrInterrupted
	Placeholder string
	Initial     string
	Stdin       *os.File
	Output      io.Writer
	MaxBytes    int
	Problem     string // what was wrong with the last answer
}

type secretModel struct {
	options     SecretOptions
	input       textinput.Model
	value       []byte
	err         error
	confirmed   bool
	canceled    bool
	interrupted bool
	width       int
}

// Secret reads one hidden value from an interactive terminal. The value is
// only returned to the caller and is never included in the prompt view or
// validation error.
func Secret(options SecretOptions) ([]byte, error) {
	if options.Stdin == nil {
		options.Stdin = os.Stdin
	}
	if err := selector.RequireTerminal(options.Stdin); err != nil {
		return nil, err
	}
	if err := canceledBeforeRun(options.Context, "could not read the hidden input; run this in an interactive terminal"); err != nil {
		return nil, err
	}
	if options.Output == nil {
		options.Output = os.Stderr
	}
	if options.MaxBytes <= 0 {
		options.MaxBytes = 64 << 10
	}
	options.Title = selector.SanitizeText(options.Title)
	options.Description = selector.SanitizeText(options.Description)
	options.Placeholder = selector.SanitizeText(options.Placeholder)
	input := textinput.New()
	input.Placeholder = options.Placeholder
	input.EchoMode = textinput.EchoPassword
	input.EchoCharacter = '•'
	configureInputStyles(&input, options.Context)
	// Allow one extra rune so an over-limit input is rejected instead of being
	// silently truncated by bubbles/textinput.
	input.CharLimit = options.MaxBytes + 1
	input.SetValue(options.Initial)
	input.Focus()
	model := secretModel{options: options, input: input, width: 80}
	if options.Problem != "" {
		model.err = errors.New(options.Problem)
	}
	var programOptions []tea.ProgramOption
	if options.Context != nil {
		programOptions = append(programOptions, tea.WithContext(options.Context))
	}
	final, err := selector.RunScreen(options.Stdin, options.Output, model, programOptions...)
	if err != nil {
		return nil, runFailure(options.Context, err, "could not read the hidden input; run this in an interactive terminal")
	}
	result := final.(secretModel)
	if result.interrupted {
		clear(result.value)
		return nil, ErrInterrupted
	}
	if result.canceled || !result.confirmed {
		clear(result.value)
		return nil, ErrCanceled
	}
	return result.value, nil
}

func (m secretModel) Init() tea.Cmd { return tea.Batch(selector.RequestBackground(), textinput.Blink) }

func (m secretModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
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
			value := []byte(m.input.Value())
			if len(value) > m.options.MaxBytes {
				clear(value)
				m.err = fmt.Errorf("this value is too long (at most %d bytes)", m.options.MaxBytes)
				return m, nil
			}
			m.input.SetValue("")
			m.err = nil
			m.value, m.confirmed = value, true
			return m, tea.Quit
		}
	}
	previous := m.input.Value()
	m.input, command = m.input.Update(message)
	if m.input.Value() != previous {
		m.err = nil
	}
	return m, command
}

func (m secretModel) View() tea.View { return selector.NewView(m.options.Context, m.render()) }

func (m secretModel) render() string {
	width := promptWidth(m.width)
	styles := promptStyles(m.options.Context)
	input := m.input
	input.SetWidth(promptInputWidth(width))
	input.Placeholder = selector.SanitizeText(input.Placeholder)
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
