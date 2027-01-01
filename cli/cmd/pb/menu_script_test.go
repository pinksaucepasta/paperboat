package main

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// menuStep is what a person does in one menu: type something, change rows with an arrow key, then press a
// key on a row (Enter when key is empty).
type menuStep struct {
	typed  string
	cycle  []string
	pick   string
	key    string
	cancel bool
}

// menuScript answers every menu, question and command a screen opens and records them.
type menuScript struct {
	t             *testing.T
	steps         []menuStep
	titles        []string
	menus         []selector.Options
	answers       map[string]string // text prompts, by title
	yes           bool
	cancelAnswers bool // Esc on every text prompt, which is then listed in asked
	asked         []string
	explained     string                         // what the last question said below its title
	output        func([]string) (string, error) // what a pb command prints
	runs          [][]string
	shown         []string
	texts         []string // the text of each shown page
	copied        []string
}

func (s *menuScript) menu(options selector.Options) (selector.Result, error) {
	s.t.Helper()
	if options.RefreshNow { // what the open menu does by itself, until nothing runs behind it any more
		for {
			rows, err := options.Refresh(options.Context)
			if err == nil {
				options.Items = rows
			}
			if options.Busy == nil || options.Busy() == "" {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if options.FreshSubtitle != nil {
			options.Subtitle = options.FreshSubtitle()
		}
	}
	s.titles, s.menus = append(s.titles, options.Title), append(s.menus, options)
	if len(s.steps) == 0 {
		return selector.Result{}, selector.ErrCanceled
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	if step.cancel {
		return selector.Result{}, selector.ErrCanceled
	}
	rows := options.Items
	for _, id := range step.cycle {
		rows = options.Cycle(id, 1)
	}
	if step.typed != "" {
		rows = append(options.Typed(step.typed), rows...)
	}
	action := ""
	if step.key != "" {
		index := slices.IndexFunc(options.Keys, func(key selector.Key) bool { return key.Key == step.key })
		if index < 0 {
			s.t.Fatalf("menu %q has no key %s", options.Title, step.key)
		}
		action = options.Keys[index].Action
	}
	index := slices.IndexFunc(rows, func(item selector.Item) bool { return item.ID == step.pick })
	if index < 0 {
		s.t.Fatalf("menu %q offers %v, not %q", options.Title, itemIDs(rows), step.pick)
	}
	return selector.Result{Item: rows[index], Action: action}, nil
}

func itemIDs(items []selector.Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func (s *menuScript) command(ctx context.Context) *cobra.Command {
	ctx = withHomeDependencies(ctx, func(d *homeDependencies) {
		d.menu = s.menu
		d.confirm = func(options prompt.ConfirmOptions) (bool, error) {
			s.asked, s.explained = append(s.asked, options.Title), options.Description
			return s.yes, nil
		}
		d.promptText = func(options prompt.TextOptions) (string, error) {
			if s.cancelAnswers {
				s.asked = append(s.asked, options.Title)
				return "", prompt.ErrCanceled
			}
			value, ok := s.answers[options.Title]
			if !ok {
				s.t.Fatalf("unexpected question %q", options.Title)
			}
			if options.Validate != nil {
				if err := options.Validate(value); err != nil {
					return "", err
				}
			}
			return value, nil
		}
		d.loading = func(command *cobra.Command, _, _ string, work func(context.Context) error) error {
			return work(command.Context())
		}
		d.showText = func(_ *cobra.Command, title, text string) error {
			s.shown, s.texts = append(s.shown, title), append(s.texts, text)
			return nil
		}
		d.copy = func(_ io.Writer, text string) bool { s.copied = append(s.copied, text); return true }
		d.newRoot = func() *cobra.Command {
			root := &cobra.Command{Use: "pb", SilenceErrors: true, SilenceUsage: true, DisableFlagParsing: true, Args: cobra.ArbitraryArgs}
			root.RunE = func(command *cobra.Command, args []string) error {
				args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--no-customization" })
				s.runs = append(s.runs, args)
				if s.output == nil {
					return nil
				}
				text, err := s.output(args)
				_, _ = io.WriteString(command.OutOrStdout(), text)
				return err
			}
			return root
		}
	})
	parent := &cobra.Command{Use: "pb"}
	parent.SetContext(ctx)
	parent.Flags().Bool("no-customization", true, "")
	parent.SetIn(strings.NewReader(""))
	parent.SetOut(&bytes.Buffer{})
	parent.SetErr(&bytes.Buffer{})
	return parent
}
