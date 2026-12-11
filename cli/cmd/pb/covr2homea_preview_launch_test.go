package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

var (
	covR2HomeAErrValidationRejected = errors.New("covR2HomeA scripted prompt rejected the value")
	covR2HomeAErrTunnelClient       = errors.New("covR2HomeA tunnel client must not be built")
	covR2HomeAErrPreviewClient      = errors.New("covR2HomeA preview client must not be built")
)

const (
	covR2HomeALeaseID       = "prv_r2homea_1"
	covR2HomeALeaseEndpoint = "https://quiet-river-7.preview.example.test"
)

func covR2HomeAIDs(items []selector.Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func covR2HomeAAssertIDs(t *testing.T, what string, items []selector.Item, want []string) {
	t.Helper()
	if got := covR2HomeAIDs(items); !slices.Equal(got, want) {
		t.Errorf("%s ids = %v, want %v", what, got, want)
	}
}

type covR2HomeAStep struct {
	pick string
	err  error
}

type covR2HomeAChooser struct {
	t      *testing.T
	steps  []covR2HomeAStep
	pos    int
	titles []string
	offers [][]selector.Item
}

func (c *covR2HomeAChooser) choose(_ *cobra.Command, title string, items []selector.Item) (selector.Item, error) {
	c.titles = append(c.titles, title)
	c.offers = append(c.offers, append([]selector.Item(nil), items...))
	if c.pos >= len(c.steps) {
		c.t.Errorf("unexpected choose %q with ids %v", title, covR2HomeAIDs(items))
		return selector.Item{}, selector.ErrCanceled
	}
	step := c.steps[c.pos]
	c.pos++
	if step.err != nil {
		return selector.Item{}, step.err
	}
	for _, item := range items {
		if item.ID == step.pick {
			return item, nil
		}
	}
	c.t.Errorf("choose %q: scripted pick %q not offered in %v", title, step.pick, covR2HomeAIDs(items))
	return selector.Item{}, selector.ErrCanceled
}

// covR2HomeATexter answers text prompts by title and, like prompt.Text, runs
// the prompt's Validate on the value before returning it: a rejected value
// comes back as covR2HomeAErrValidationRejected instead of the value.
type covR2HomeATexter struct {
	t              *testing.T
	values         map[string]string
	titles         []string
	validationErrs map[string]error
}

func (x *covR2HomeATexter) text(opts prompt.TextOptions) (string, error) {
	x.titles = append(x.titles, opts.Title)
	value, ok := x.values[opts.Title]
	if !ok {
		x.t.Errorf("unexpected text prompt %q", opts.Title)
		return "", prompt.ErrCanceled
	}
	if opts.Validate != nil {
		if err := opts.Validate(value); err != nil {
			if x.validationErrs == nil {
				x.validationErrs = map[string]error{}
			}
			x.validationErrs[opts.Title] = err
			return "", fmt.Errorf("%w: %v", covR2HomeAErrValidationRejected, err)
		}
	}
	return value, nil
}

type covR2HomeAConfirmer struct {
	t       *testing.T
	answers []bool
	pos     int
	titles  []string
	descs   []string
}

func (c *covR2HomeAConfirmer) confirm(opts prompt.ConfirmOptions) (bool, error) {
	c.titles = append(c.titles, opts.Title)
	c.descs = append(c.descs, opts.Description)
	if c.pos >= len(c.answers) {
		c.t.Errorf("unexpected confirm %q", opts.Title)
		return false, prompt.ErrCanceled
	}
	answer := c.answers[c.pos]
	c.pos++
	return answer, nil
}

type covR2HomeAShown struct {
	title   string
	content string
}

type covR2HomeARecorder struct {
	mu      sync.Mutex
	execs   [][]string
	shown   []covR2HomeAShown
	cursors []string
}

func (r *covR2HomeARecorder) recordExec(args []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.execs = append(r.execs, append([]string(nil), args...))
}

func (r *covR2HomeARecorder) executions() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]string, 0, len(r.execs))
	for _, args := range r.execs {
		out = append(out, append([]string(nil), args...))
	}
	return out
}

func covR2HomeAExecsEqual(a, b [][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !slices.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func (r *covR2HomeARecorder) recordShown(title, content string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shown = append(r.shown, covR2HomeAShown{title: title, content: content})
}

func (r *covR2HomeARecorder) shownResults() []covR2HomeAShown {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]covR2HomeAShown(nil), r.shown...)
}

func (r *covR2HomeARecorder) recordCursor(cursor string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cursors = append(r.cursors, cursor)
}

func (r *covR2HomeARecorder) requestedCursors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cursors...)
}

type covR2HomeAFixture struct {
	t             *testing.T
	rec           *covR2HomeARecorder
	chooser       *covR2HomeAChooser
	texter        *covR2HomeATexter
	confirmer     *covR2HomeAConfirmer
	out           *bytes.Buffer
	previewClient func(*cobra.Command) (*api.Client, error)
	tunnelClient  func(*cobra.Command) (*api.Client, error)
}

func covR2HomeANewFixture(t *testing.T) *covR2HomeAFixture {
	t.Helper()
	f := &covR2HomeAFixture{t: t, rec: &covR2HomeARecorder{}, out: &bytes.Buffer{}}
	f.chooser = &covR2HomeAChooser{t: t}
	f.texter = &covR2HomeATexter{t: t, values: map[string]string{}}
	f.confirmer = &covR2HomeAConfirmer{t: t}
	return f
}

func (f *covR2HomeAFixture) command() *cobra.Command {
	ctx := f.t.Context()
	if f.previewClient != nil {
		deps := defaultPreviewDependencies()
		deps.client = f.previewClient
		ctx = context.WithValue(ctx, previewDependenciesKey{}, deps)
	}
	if f.tunnelClient != nil {
		clientFn := f.tunnelClient
		ctx = withTunnelDependencies(ctx, func(d *tunnelDependencies) { d.client = clientFn })
	}
	ctx = withHomeDependencies(ctx, func(d *homeDependencies) {
		d.choose = f.chooser.choose
		d.confirm = f.confirmer.confirm
		d.promptText = f.texter.text
		d.loading = func(command *cobra.Command, _ string, _ string, work func(context.Context) error) error {
			return work(command.Context())
		}
		d.showText = func(_ *cobra.Command, title, content string) error {
			f.rec.recordShown(title, content)
			return nil
		}
		d.newRoot = f.newRoot
	})
	parent := &cobra.Command{Use: "pb"}
	parent.SetContext(ctx)
	parent.Flags().Bool("no-customization", true, "")
	parent.SetIn(strings.NewReader(""))
	parent.SetOut(f.out)
	parent.SetErr(&bytes.Buffer{})
	return parent
}

// covR2HomeAChildArgs drops the leading global flag interactiveArgs
// prepends for the parent's --no-customization. With flag parsing enabled
// Cobra consumes it as the root's persistent flag; the raw leaves below
// disable parsing, so the recorder drops it instead. Everything after it
// is exactly what the product built, in order.
func covR2HomeAChildArgs(args []string) []string {
	if len(args) > 0 && args[0] == "--no-customization" {
		return args[1:]
	}
	return args
}

// newRoot records the raw argv of every child the menu runs. The leaves
// disable flag parsing so the recorded args are exactly what the product
// built, in order, and write two lines like a real command result.
func (f *covR2HomeAFixture) newRoot() *cobra.Command {
	root := &cobra.Command{Use: "pb", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("no-customization", false, "")
	previewCmd := &cobra.Command{Use: "preview", DisableFlagParsing: true, SilenceErrors: true, SilenceUsage: true, RunE: func(c *cobra.Command, args []string) error {
		f.rec.recordExec(append([]string{"preview"}, covR2HomeAChildArgs(args)...))
		_, err := c.OutOrStdout().Write([]byte("first line\nsecond line\n"))
		return err
	}}
	createCmd := &cobra.Command{Use: "create", DisableFlagParsing: true, SilenceErrors: true, SilenceUsage: true, RunE: func(c *cobra.Command, args []string) error {
		f.rec.recordExec(append([]string{"tunnel", "create"}, covR2HomeAChildArgs(args)...))
		_, err := c.OutOrStdout().Write([]byte("first line\nsecond line\n"))
		return err
	}}
	tunnelCmd := &cobra.Command{Use: "tunnel", SilenceErrors: true, SilenceUsage: true}
	tunnelCmd.AddCommand(createCmd)
	root.AddCommand(previewCmd, tunnelCmd)
	return root
}

func TestCovR2HomeAPreviewLaunchBuildsExpectedArgs(t *testing.T) {
	tests := []struct {
		name        string
		access      string
		mode        string
		texts       map[string]string
		wantExec    []string
		wantShown   string // empty means a streamed foreground run
		wantPrompts []string
	}{
		{
			name:        "public foreground streams without access flag",
			access:      "public",
			mode:        "foreground",
			texts:       map[string]string{"Share a local app": "3000"},
			wantExec:    []string{"preview", "3000"},
			wantPrompts: []string{"Share a local app"},
		},
		{
			name:        "private background carries ttl and access flag",
			access:      "private",
			mode:        "background",
			texts:       map[string]string{"Share a local app": "3000", "Preview lifetime": "30m"},
			wantExec:    []string{"preview", "3000", "--background", "--ttl", "30m", "--private"},
			wantShown:   "pb preview 3000",
			wantPrompts: []string{"Share a local app", "Preview lifetime"},
		},
		{
			name:        "team durable becomes tunnel create",
			access:      "team",
			mode:        "durable",
			texts:       map[string]string{"Share a local app": "3000", "Tunnel name": "my-app"},
			wantExec:    []string{"tunnel", "create", "my-app", "--from", "http://127.0.0.1:3000", "--team"},
			wantShown:   "pb tunnel create",
			wantPrompts: []string{"Share a local app", "Tunnel name"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := covR2HomeANewFixture(t)
			f.texter.values = test.texts
			f.chooser.steps = []covR2HomeAStep{{pick: test.access}, {pick: test.mode}}
			if err := actionHomePreviewLaunch(f.command()); err != nil {
				t.Fatalf("actionHomePreviewLaunch: %v", err)
			}
			if got := f.rec.executions(); len(got) != 1 || !slices.Equal(got[0], test.wantExec) {
				t.Errorf("executions = %v, want [%v]", got, test.wantExec)
			}
			if !slices.Equal(f.texter.titles, test.wantPrompts) {
				t.Errorf("prompt titles = %v, want %v", f.texter.titles, test.wantPrompts)
			}
			if len(f.texter.validationErrs) != 0 {
				t.Errorf("validation errors = %v, want none for valid values", f.texter.validationErrs)
			}
			if !slices.Equal(f.chooser.titles, []string{"Who can open it?", "How long should it run?"}) {
				t.Errorf("choose titles = %v", f.chooser.titles)
			}
			if len(f.chooser.offers) != 2 {
				t.Fatalf("choose calls = %d, want 2", len(f.chooser.offers))
			}
			covR2HomeAAssertIDs(t, "access choices", f.chooser.offers[0], []string{"private", "team", "public"})
			covR2HomeAAssertIDs(t, "mode choices", f.chooser.offers[1], []string{"foreground", "background", "durable"})
			if len(f.confirmer.titles) != 0 {
				t.Errorf("confirmations = %v, want none during launch", f.confirmer.titles)
			}
			if f.chooser.pos != len(f.chooser.steps) {
				t.Errorf("chooser consumed %d of %d steps", f.chooser.pos, len(f.chooser.steps))
			}
			if test.wantShown == "" {
				if got := f.rec.shownResults(); len(got) != 0 {
					t.Errorf("shown = %+v, want streamed foreground output with no viewer", got)
				}
				if !strings.Contains(f.out.String(), "first line\nsecond line") {
					t.Errorf("parent output = %q, want the streamed command output", f.out.String())
				}
			} else {
				want := []covR2HomeAShown{{title: test.wantShown, content: "first line\nsecond line"}}
				if got := f.rec.shownResults(); !slices.Equal(got, want) {
					t.Errorf("shown = %+v, want %+v", got, want)
				}
				if strings.Contains(f.out.String(), "first line") {
					t.Errorf("captured result leaked to parent output %q", f.out.String())
				}
			}
		})
	}
}

func TestCovR2HomeAPreviewLaunchRejectsInvalidPromptValues(t *testing.T) {
	bothChooses := []string{"Who can open it?", "How long should it run?"}
	tests := []struct {
		name              string
		texts             map[string]string
		steps             []covR2HomeAStep
		wantValidateTitle string
		wantValidateText  string
		wantPrompts       []string
		wantChooseTitles  []string
	}{
		{
			name:              "invalid target",
			texts:             map[string]string{"Share a local app": "0"},
			wantValidateTitle: "Share a local app",
			wantValidateText:  "port must be between 1 and 65535",
			wantPrompts:       []string{"Share a local app"},
		},
		{
			name:              "ttl over 24h",
			texts:             map[string]string{"Share a local app": "3000", "Preview lifetime": "25h"},
			steps:             []covR2HomeAStep{{pick: "private"}, {pick: "background"}},
			wantValidateTitle: "Preview lifetime",
			wantValidateText:  "no longer than 24h",
			wantPrompts:       []string{"Share a local app", "Preview lifetime"},
			wantChooseTitles:  bothChooses,
		},
		{
			name:              "ttl zero",
			texts:             map[string]string{"Share a local app": "3000", "Preview lifetime": "0s"},
			steps:             []covR2HomeAStep{{pick: "public"}, {pick: "background"}},
			wantValidateTitle: "Preview lifetime",
			wantValidateText:  "no longer than 24h",
			wantPrompts:       []string{"Share a local app", "Preview lifetime"},
			wantChooseTitles:  bothChooses,
		},
		{
			name:              "invalid tunnel name",
			texts:             map[string]string{"Share a local app": "3000", "Tunnel name": "bad name!"},
			steps:             []covR2HomeAStep{{pick: "team"}, {pick: "durable"}},
			wantValidateTitle: "Tunnel name",
			wantValidateText:  "letters, numbers",
			wantPrompts:       []string{"Share a local app", "Tunnel name"},
			wantChooseTitles:  bothChooses,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := covR2HomeANewFixture(t)
			f.texter.values = test.texts
			f.chooser.steps = test.steps
			err := actionHomePreviewLaunch(f.command())
			if !errors.Is(err, covR2HomeAErrValidationRejected) {
				t.Fatalf("err = %v, want the scripted validation rejection", err)
			}
			verr, ok := f.texter.validationErrs[test.wantValidateTitle]
			if !ok {
				t.Fatalf("validation errors = %v, want one for %q", f.texter.validationErrs, test.wantValidateTitle)
			}
			if !strings.Contains(verr.Error(), test.wantValidateText) {
				t.Errorf("validation error = %q, want it to contain %q", verr.Error(), test.wantValidateText)
			}
			if got := f.rec.executions(); len(got) != 0 {
				t.Errorf("executions = %v, want nothing executed for a rejected value", got)
			}
			if got := f.rec.shownResults(); len(got) != 0 {
				t.Errorf("shown = %+v, want nothing displayed", got)
			}
			if !slices.Equal(f.texter.titles, test.wantPrompts) {
				t.Errorf("prompt titles = %v, want %v", f.texter.titles, test.wantPrompts)
			}
			if !slices.Equal(f.chooser.titles, test.wantChooseTitles) {
				t.Errorf("choose titles = %v, want %v", f.chooser.titles, test.wantChooseTitles)
			}
		})
	}
}

func TestCovR2HomeAPreviewsDispatchesToPreviewListAndLoopsOnCancel(t *testing.T) {
	f := covR2HomeANewFixture(t)
	f.previewClient = func(*cobra.Command) (*api.Client, error) {
		return covR2HomeAPreviewClient(t, f.rec, map[string]string{"": ""}), nil
	}
	tunnelBuilt := 0
	f.tunnelClient = func(*cobra.Command) (*api.Client, error) {
		tunnelBuilt++
		return nil, covR2HomeAErrTunnelClient
	}
	f.chooser.steps = []covR2HomeAStep{
		{pick: "previews"},
		{pick: covR2HomeALeaseID},
		{pick: "status"},
		{err: selector.ErrCanceled}, // leave the preview list: back to this menu, not a failure
		{err: selector.ErrCanceled}, // leave this menu
	}
	err := actionHomePreviews(f.command())
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
	}
	if tunnelBuilt != 0 {
		t.Errorf("tunnel client built %d times, want 0: previews must open the preview list", tunnelBuilt)
	}
	if got := f.rec.requestedCursors(); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("requested cursors = %q, want two first-page loads", got)
	}
	if got := f.rec.executions(); len(got) != 1 || !slices.Equal(got[0], []string{"preview", "status", covR2HomeALeaseID}) {
		t.Errorf("executions = %v, want exactly [preview status %s]", got, covR2HomeALeaseID)
	}
	wantShown := []covR2HomeAShown{{title: "pb preview status", content: "first line\nsecond line"}}
	if got := f.rec.shownResults(); !slices.Equal(got, wantShown) {
		t.Errorf("shown = %+v, want %+v (a cancel must not be displayed as a failure)", got, wantShown)
	}
	wantTitles := []string{"Share a local app", "Running previews", "Preview " + covR2HomeALeaseEndpoint, "Running previews", "Share a local app"}
	if !slices.Equal(f.chooser.titles, wantTitles) {
		t.Errorf("choose titles = %v, want %v", f.chooser.titles, wantTitles)
	}
	if len(f.chooser.offers) != 5 {
		t.Fatalf("choose calls = %d, want 5", len(f.chooser.offers))
	}
	covR2HomeAAssertIDs(t, "previews menu", f.chooser.offers[0], []string{"new", "previews", "tunnels"})
	covR2HomeAAssertIDs(t, "lease actions", f.chooser.offers[2], []string{"status", "stop"})
	if f.chooser.pos != len(f.chooser.steps) {
		t.Errorf("chooser consumed %d of %d steps", f.chooser.pos, len(f.chooser.steps))
	}
}

func TestCovR2HomeAPreviewsShowsFailureOnceAndContinues(t *testing.T) {
	f := covR2HomeANewFixture(t)
	tunnelBuilt, previewBuilt := 0, 0
	f.tunnelClient = func(*cobra.Command) (*api.Client, error) {
		tunnelBuilt++
		return nil, covR2HomeAErrTunnelClient
	}
	f.previewClient = func(*cobra.Command) (*api.Client, error) {
		previewBuilt++
		return nil, covR2HomeAErrPreviewClient
	}
	f.chooser.steps = []covR2HomeAStep{
		{pick: "tunnels"},
		{err: selector.ErrCanceled},
	}
	err := actionHomePreviews(f.command())
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (the menu continues after a displayed failure)", err)
	}
	if tunnelBuilt != 1 || previewBuilt != 0 {
		t.Errorf("clients built tunnel=%d preview=%d, want tunnel only", tunnelBuilt, previewBuilt)
	}
	shown := f.rec.shownResults()
	if len(shown) != 1 {
		t.Fatalf("shown = %+v, want the failure displayed exactly once", shown)
	}
	if shown[0].title != "Action needs attention" || !strings.Contains(shown[0].content, "Your menu is still available") {
		t.Errorf("failure display = %+v, want the attention viewer keeping the menu available", shown[0])
	}
	if got := f.rec.executions(); len(got) != 0 {
		t.Errorf("executions = %v, want none", got)
	}
	if len(f.texter.titles) != 0 {
		t.Errorf("text prompts = %v, want none: tunnels must not open the launch prompt", f.texter.titles)
	}
	if len(f.chooser.offers) != 2 {
		t.Fatalf("choose calls = %d, want 2 (menu, then menu again)", len(f.chooser.offers))
	}
	covR2HomeAAssertIDs(t, "previews menu", f.chooser.offers[0], []string{"new", "previews", "tunnels"})
}
