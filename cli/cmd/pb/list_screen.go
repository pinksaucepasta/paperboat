package main

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// listScreen shows what load returns as a menu and acts on the choice, again and again until the menu is left. What
// was loaded before shows at once and is brought up to date behind the menu; without it the screen that opened this
// one stays until the rows are there, or the loading page takes its place.
type listScreen[T any] struct {
	id     string // names what was loaded before; the same list has the same id
	title  string // of the loading page
	detail string
	load   func(context.Context) (T, error)
	menu   func(T) selector.Options
	// act does what a key does with a row. ErrCanceled says nothing changed, so the rows need no reload.
	act   func(T, selector.Result) error
	every time.Duration // how often the open menu reloads; 0 never
	// pick: the menu only leads to its rows. The only row is then taken without showing the menu, going back from it
	// leaves this screen too, and so does an action that took the last row away.
	pick bool
}

func (s listScreen[T]) run(command *cobra.Command) error {
	home, _ := command.Context().Value(homeDataKey{}).(*homeData)
	var rows latest[T]
	known, acted, taken := false, false, ""
	if values, ok := home.lastRows(s.id).(T); ok {
		rows.value, known = values, true
	}
	load := func(ctx context.Context) (T, error) {
		values, err := s.load(ctx)
		if err == nil && ctx.Err() == nil {
			rows.set(ctx, values)
			home.keepRows(s.id, values)
		}
		return values, err
	}
	for {
		if !known {
			if _, err := homeLoad(command, s.title, s.detail, load); err != nil {
				return friendlyCommandError(err)
			}
		}
		options := s.menu(rows.get())
		if s.pick && known && len(options.Items) < 2 {
			known = false // is it still the only one?
			continue
		}
		if s.pick && len(options.Items) == 0 && acted {
			return selector.ErrCanceled
		}
		if s.pick && len(options.Items) == 1 {
			if options.Items[0].ID == taken {
				return selector.ErrCanceled // it was taken and nothing else came of it
			}
			taken = options.Items[0].ID
			if err := s.act(rows.get(), selector.Result{Item: options.Items[0]}); err != nil {
				return err
			}
			acted = true
			continue
		}
		options.Context, options.Stdin, options.Output = command.Context(), os.Stdin, command.ErrOrStderr()
		options.Refresh = func(ctx context.Context) ([]selector.Item, error) {
			values, err := load(ctx)
			return s.menu(values).Items, err
		}
		options.FreshSubtitle = func() string { return s.menu(rows.get()).Subtitle }
		options.RefreshNow, options.RefreshEvery = known, s.every
		if s.every == 0 {
			options.RefreshEvery = -1
		}
		selection, err := homeDependenciesOf(command.Context()).menu(options)
		if err != nil {
			return err
		}
		known = true
		if selection.Action == "refresh" {
			continue
		}
		err = s.act(rows.get(), selection)
		switch {
		case errors.Is(err, selector.ErrInterrupted):
			return err
		case err == nil:
			known, acted, taken = false, true, ""
		case !interactiveCanceled(err):
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
			known = false
		}
	}
}

// latest hands a value between a menu's refresh and the screen.
type latest[T any] struct {
	mu    sync.Mutex
	value T
}

func (l *latest[T]) get() T {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.value
}

// set keeps the value unless the menu that asked for it is gone.
func (l *latest[T]) set(ctx context.Context, value T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ctx.Err() == nil {
		l.value = value
	}
}

// lastRows is what a list showed the last time it was open under this home screen, nil when it was not.
func (h *homeData) lastRows(id string) any {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rows[id]
}

func (h *homeData) keepRows(id string, values any) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rows == nil {
		h.rows = map[string]any{}
	}
	h.rows[id] = values
}

// pickIn is chooseIn, except that the only row is taken without asking. only says so: going back from it then has no
// menu to go back to and leaves the caller as well.
func pickIn(command *cobra.Command, options selector.Options) (item selector.Item, only bool, err error) {
	if len(options.Items) == 1 {
		return options.Items[0], true, nil
	}
	item, err = chooseIn(command, options)
	return item, false, err
}
