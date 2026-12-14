package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

func covR2HomeBIDs(items []selector.Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func covR2HomeBAssertIDs(t *testing.T, what string, items []selector.Item, want []string) {
	t.Helper()
	if got := covR2HomeBIDs(items); !slices.Equal(got, want) {
		t.Errorf("%s ids = %v, want %v", what, got, want)
	}
}

type covR2HomeBStep struct {
	pick string
	err  error
}

type covR2HomeBChooser struct {
	t      *testing.T
	steps  []covR2HomeBStep
	pos    int
	offers [][]selector.Item
	titles []string
}

func (c *covR2HomeBChooser) choose(_ *cobra.Command, title string, items []selector.Item) (selector.Item, error) {
	c.titles = append(c.titles, title)
	c.offers = append(c.offers, append([]selector.Item(nil), items...))
	if c.pos >= len(c.steps) {
		c.t.Errorf("unexpected choose %q with ids %v", title, covR2HomeBIDs(items))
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
	c.t.Errorf("choose %q: scripted pick %q not offered in %v", title, step.pick, covR2HomeBIDs(items))
	return selector.Item{}, selector.ErrCanceled
}

type covR2HomeBConfirmer struct {
	t       *testing.T
	answers []bool
	pos     int
	titles  []string
	descs   []string
}

func (c *covR2HomeBConfirmer) confirm(opts prompt.ConfirmOptions) (bool, error) {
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

type covR2HomeBExec struct {
	args       []string
	wait       bool
	confirming any
}

type covR2HomeBShown struct {
	title   string
	content string
}

type covR2HomeBRecorder struct {
	mu      sync.Mutex
	execs   []covR2HomeBExec
	shown   []covR2HomeBShown
	cursors []string
}

func (r *covR2HomeBRecorder) recordCursor(cursor string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cursors = append(r.cursors, cursor)
}

func (r *covR2HomeBRecorder) snapshotCursors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cursors...)
}

func covR2HomeBWriteData(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
}

func covR2HomeBTunnel(state string) api.Tunnel {
	return api.Tunnel{
		Schema: api.TunnelV1Schema, Kind: "tunnel", ID: "tun_1", AccountID: "acc_1",
		Generation: 3, ETag: `"tunnel:tun_1:3"`, Name: "demo", AccessMode: "private",
		DesiredState: state, StableEndpointID: "endpoint_123e4567-e89b-42d3-a456-426614174000",
		StableEndpoint:  "https://123e4567-e89b-42d3-a456-426614174000.tunnels.example.test",
		CreatedByHostID: "host_1", CreatedByActorID: "user_1", SummaryCode: "ready",
		CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(2, 0).UTC(),
	}
}

func covR2HomeBDomain() api.TunnelDomain {
	return api.TunnelDomain{
		Schema: api.TunnelV1Schema, Kind: "domain_binding", ID: "domain_1",
		AccountID: "account_1", TunnelID: "tun_1", RouteID: "route_1",
		Hostname: "app.example.test", MatchType: "exact", CertificateStrategy: "managed",
		State: "ready", DNS: tunnelv1.DomainDNS{Target: "edge.example.test"},
		Certificate: tunnelv1.DomainCertificate{State: "ready"},
		Generation:  2, ETag: `"domain:domain_1:2"`,
	}
}

func covR2HomeBRoute() api.TunnelRoute {
	return api.TunnelRoute{
		Schema: api.TunnelV1Schema, Kind: "route", ID: "route_1", TunnelID: "tun_1",
		Name: "api", Protocol: "http", HostMatch: api.TunnelRouteHostMatch{Type: "catch_all"},
		Origin:               api.TunnelRouteOrigin{Scheme: "http", Address: "127.0.0.1:8080", PreserveHost: true},
		ConnectTimeoutMS:     10000,
		IdleTimeoutMS:        300000,
		MaxConcurrentStreams: 128,
		DesiredState:         "active",
		Generation:           2,
		ETag:                 `"route:route_1:2"`,
	}
}

// covR2HomeBContext wires the scripted home seams (choose/confirm/loading/showText/newRoot)
// plus, when client is non-nil, the tunnel client seam.
func covR2HomeBContext(t *testing.T, chooser *covR2HomeBChooser, confirmer *covR2HomeBConfirmer, rec *covR2HomeBRecorder, client *api.Client) context.Context {
	t.Helper()
	ctx := withHomeDependencies(t.Context(), func(d *homeDependencies) {
		d.choose = chooser.choose
		d.confirm = confirmer.confirm
		d.loading = func(command *cobra.Command, _ string, _ string, work func(context.Context) error) error {
			return work(command.Context())
		}
		d.showText = func(_ *cobra.Command, title, content string) error {
			rec.shown = append(rec.shown, covR2HomeBShown{title: title, content: content})
			return nil
		}
		d.newRoot = func() *cobra.Command {
			root := &cobra.Command{Use: "pb", SilenceErrors: true, SilenceUsage: true}
			root.PersistentFlags().Bool("no-customization", false, "")
			tunnelCmd := &cobra.Command{Use: "tunnel", SilenceErrors: true, SilenceUsage: true, RunE: func(c *cobra.Command, args []string) error {
				wait, _ := c.Flags().GetBool("wait")
				rec.execs = append(rec.execs, covR2HomeBExec{
					args:       append([]string{"tunnel"}, args...),
					wait:       wait,
					confirming: c.Context().Value(homeInteractiveConfirmation{}),
				})
				return nil
			}}
			tunnelCmd.Flags().Bool("wait", false, "")
			root.AddCommand(tunnelCmd)
			return root
		}
	})
	if client != nil {
		ctx = withTunnelDependencies(ctx, func(d *tunnelDependencies) {
			d.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
		})
	}
	return ctx
}

func covR2HomeBCommand(ctx context.Context) *cobra.Command {
	parent := &cobra.Command{Use: "pb"}
	parent.SetContext(ctx)
	parent.Flags().Bool("no-customization", true, "")
	parent.SetOut(&bytes.Buffer{})
	parent.SetErr(&bytes.Buffer{})
	return parent
}

func TestCovR2HomeBTunnelHomeActionsToggleFollowsPausedState(t *testing.T) {
	running := tunnelHomeActions(false)
	paused := tunnelHomeActions(true)
	covR2HomeBAssertIDs(t, "running tunnel", running, []string{"status", "route", "domain", "logs", "pause", "delete"})
	covR2HomeBAssertIDs(t, "paused tunnel", paused, []string{"status", "route", "domain", "logs", "resume", "delete"})
	if len(running) != 6 || len(paused) != 6 {
		t.Fatalf("lens = %d/%d, want 6/6", len(running), len(paused))
	}
	for _, index := range []int{0, 1, 2, 3, 5} {
		if running[index] != paused[index] {
			t.Errorf("item %d changed with state: %+v vs %+v", index, running[index], paused[index])
		}
	}
	wantPause := selector.Item{ID: "pause", Title: "Pause", Description: "Stop new traffic; keep its settings"}
	wantResume := selector.Item{ID: "resume", Title: "Resume", Description: "Serve its routes again"}
	if running[4] != wantPause {
		t.Errorf("running toggle = %+v, want %+v", running[4], wantPause)
	}
	if paused[4] != wantResume {
		t.Errorf("paused toggle = %+v, want %+v", paused[4], wantResume)
	}
}

func TestCovR2HomeBPromptInventoryFiltersTrimsPrefillsAndOmitsEmpty(t *testing.T) {
	var initials, titles []string
	answers := []string{"  spaced  ", "   ", "  acct_9 "}
	ctx := withHomeDependencies(t.Context(), func(d *homeDependencies) {
		d.promptText = func(opts prompt.TextOptions) (string, error) {
			initials = append(initials, opts.Initial)
			titles = append(titles, opts.Title)
			answer := answers[0]
			answers = answers[1:]
			return answer, nil
		}
	})
	current := url.Values{"q": {"blue"}, "state": {"active"}, "owner": {"mine"}}
	got, err := promptInventoryFilters(covR2HomeBCommand(ctx), current)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(initials, []string{"blue", "active", "mine"}) {
		t.Errorf("prefilled initials = %v, want [blue active mine]", initials)
	}
	if !slices.Equal(titles, []string{"Search resources", "Resource state", "Resource owner"}) {
		t.Errorf("prompt titles = %v", titles)
	}
	if len(answers) != 0 {
		t.Errorf("%d scripted answers unused", len(answers))
	}
	if got.Get("q") != "spaced" || got.Get("owner") != "acct_9" {
		t.Errorf("filters = %v, want q=spaced owner=acct_9", got)
	}
	if _, present := got["state"]; present {
		t.Errorf("whitespace-only state kept: %v", got)
	}
	if len(got) != 2 {
		t.Errorf("filters = %v, want exactly 2 keys", got)
	}
}

func TestCovR2HomeBPromptInventoryFiltersCancelReturnsNil(t *testing.T) {
	calls := 0
	ctx := withHomeDependencies(t.Context(), func(d *homeDependencies) {
		d.promptText = func(prompt.TextOptions) (string, error) {
			calls++
			if calls == 2 {
				return "", prompt.ErrCanceled
			}
			return "kept", nil
		}
	})
	got, err := promptInventoryFilters(covR2HomeBCommand(ctx), url.Values{})
	if !errors.Is(err, prompt.ErrCanceled) {
		t.Fatalf("err = %v, want prompt.ErrCanceled", err)
	}
	if got != nil {
		t.Errorf("filters on cancel = %v, want nil (partial values must be dropped)", got)
	}
	if calls != 2 {
		t.Errorf("prompts asked = %d, want 2 (stop at the canceled field)", calls)
	}
}

func TestCovR2HomeBTunnelInventoryDomainDetailShowsDNSTarget(t *testing.T) {
	rec := &covR2HomeBRecorder{}
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.recordCursor(r.URL.Query().Get("cursor"))
		covR2HomeBWriteData(w, api.TunnelDomainPage{Items: []api.TunnelDomain{covR2HomeBDomain()}})
	})
	chooser := &covR2HomeBChooser{t: t, steps: []covR2HomeBStep{{pick: "domain_1"}, {err: selector.ErrCanceled}}}
	confirmer := &covR2HomeBConfirmer{t: t}
	cmd := covR2HomeBCommand(covR2HomeBContext(t, chooser, confirmer, rec, nil))
	err := actionHomeTunnelInventory(cmd, client, "tun_1", "domain")
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
	}
	if len(chooser.offers) != 2 {
		t.Fatalf("choose calls = %d, want 2", len(chooser.offers))
	}
	covR2HomeBAssertIDs(t, "domain inventory", chooser.offers[0], []string{"domain_1", "refresh"})
	if len(rec.shown) != 1 {
		t.Fatalf("shown = %+v, want exactly the domain detail", rec.shown)
	}
	want := covR2HomeBShown{title: "app.example.test", content: "ready · certificate ready\nDNS target: edge.example.test\nID: domain_1"}
	if rec.shown[0] != want {
		t.Errorf("detail = %+v, want %+v", rec.shown[0], want)
	}
	// Showing a detail returns to the loop, which reloads the same first page.
	if got := rec.snapshotCursors(); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("requested cursors = %q, want two first-page loads", got)
	}
}

func TestCovR2HomeBTunnelInventoryRouteDetailShowsHostMatch(t *testing.T) {
	rec := &covR2HomeBRecorder{}
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		covR2HomeBWriteData(w, api.TunnelRoutePage{Items: []api.TunnelRoute{covR2HomeBRoute()}})
	})
	chooser := &covR2HomeBChooser{t: t, steps: []covR2HomeBStep{{pick: "route_1"}, {err: selector.ErrCanceled}}}
	confirmer := &covR2HomeBConfirmer{t: t}
	cmd := covR2HomeBCommand(covR2HomeBContext(t, chooser, confirmer, rec, nil))
	err := actionHomeTunnelInventory(cmd, client, "tun_1", "route")
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
	}
	if len(rec.shown) != 1 {
		t.Fatalf("shown = %+v, want exactly the route detail", rec.shown)
	}
	want := covR2HomeBShown{title: "api", content: "http · active · http://127.0.0.1:8080\nID: route_1\nHost match: catch_all "}
	if rec.shown[0] != want {
		t.Errorf("detail = %+v, want %+v", rec.shown[0], want)
	}
}

func TestCovR2HomeBTunnelInventoryPaginationGuard(t *testing.T) {
	rec := &covR2HomeBRecorder{}
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		rec.recordCursor(cursor)
		next := ""
		if cursor == "" {
			next = "cursor_2"
		} else if cursor == "cursor_2" {
			next = "cursor_2" // the server repeats the cursor: the loop must refuse to follow it
		}
		covR2HomeBWriteData(w, api.TunnelDomainPage{Items: []api.TunnelDomain{covR2HomeBDomain()}, NextCursor: next})
	})
	chooser := &covR2HomeBChooser{t: t, steps: []covR2HomeBStep{{pick: "next"}, {pick: "next"}}}
	confirmer := &covR2HomeBConfirmer{t: t}
	cmd := covR2HomeBCommand(covR2HomeBContext(t, chooser, confirmer, rec, nil))
	err := actionHomeTunnelInventory(cmd, client, "tun_1", "domain")
	if err == nil || err.Error() != "tunnel pagination did not advance" {
		t.Fatalf("err = %v, want %q", err, "tunnel pagination did not advance")
	}
	if len(rec.shown) != 0 {
		t.Errorf("shown = %+v, want nothing displayed on the guard refusal", rec.shown)
	}
	if got := rec.snapshotCursors(); !slices.Equal(got, []string{"", "cursor_2"}) {
		t.Errorf("requested cursors = %q, want [\"\" cursor_2]", got)
	}
	if len(chooser.offers) != 2 {
		t.Fatalf("choose calls = %d, want 2", len(chooser.offers))
	}
	covR2HomeBAssertIDs(t, "first page", chooser.offers[0], []string{"domain_1", "refresh", "next"})
	covR2HomeBAssertIDs(t, "second page", chooser.offers[1], []string{"domain_1", "refresh", "previous", "next"})
}

func TestCovR2HomeBTunnelListPauseConfirmGateAndToggle(t *testing.T) {
	rec := &covR2HomeBRecorder{}
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		covR2HomeBWriteData(w, api.TunnelPage{Items: []api.Tunnel{covR2HomeBTunnel("active")}, Total: 1})
	})
	chooser := &covR2HomeBChooser{t: t, steps: []covR2HomeBStep{
		{pick: "tun_1"},
		{pick: "pause"},             // Confirm-No: nothing may run
		{pick: "pause"},             // Confirm-Yes: runs tunnel pause --wait
		{err: selector.ErrCanceled}, // leave the action menu; paused must now offer resume
		{err: selector.ErrCanceled}, // leave the tunnel list
	}}
	confirmer := &covR2HomeBConfirmer{t: t, answers: []bool{false, true}}
	cmd := covR2HomeBCommand(covR2HomeBContext(t, chooser, confirmer, rec, client))
	err := actionHomeTunnelList(cmd)
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
	}
	if len(rec.execs) != 1 {
		t.Fatalf("executions = %+v, want exactly the confirmed pause", rec.execs)
	}
	exec := rec.execs[0]
	if !slices.Equal(exec.args, []string{"tunnel", "pause", "tun_1"}) || !exec.wait {
		t.Errorf("pause execution = %+v, want [tunnel pause tun_1] with --wait", exec)
	}
	if exec.confirming != nil {
		t.Errorf("pause ran through the confirming runner (marker %v); pause confirms in the menu instead", exec.confirming)
	}
	if !slices.Equal(confirmer.titles, []string{"Pause tunnel demo?", "Pause tunnel demo?"}) {
		t.Errorf("confirm titles = %v", confirmer.titles)
	}
	actions := []string{"status", "route", "domain", "logs", "pause", "delete"}
	resumed := []string{"status", "route", "domain", "logs", "resume", "delete"}
	if len(chooser.offers) != 5 {
		t.Fatalf("choose calls = %d, want 5 (list, pause, pause, actions, list)", len(chooser.offers))
	}
	covR2HomeBAssertIDs(t, "tunnel list", chooser.offers[0], []string{"tun_1", "refresh", "filter"})
	covR2HomeBAssertIDs(t, "actions before pause", chooser.offers[1], actions)
	covR2HomeBAssertIDs(t, "actions after Confirm-No", chooser.offers[2], actions)
	covR2HomeBAssertIDs(t, "actions after pause", chooser.offers[3], resumed)
	covR2HomeBAssertIDs(t, "tunnel list again", chooser.offers[4], []string{"tun_1", "refresh", "filter"})
}

func TestCovR2HomeBTunnelListDeleteUsesConfirmingRunner(t *testing.T) {
	rec := &covR2HomeBRecorder{}
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		covR2HomeBWriteData(w, api.TunnelPage{Items: []api.Tunnel{covR2HomeBTunnel("active")}, Total: 1})
	})
	chooser := &covR2HomeBChooser{t: t, steps: []covR2HomeBStep{
		{pick: "tun_1"},
		{pick: "delete"},
		{err: selector.ErrCanceled},
	}}
	confirmer := &covR2HomeBConfirmer{t: t} // no answers: any menu confirmation fails the test
	cmd := covR2HomeBCommand(covR2HomeBContext(t, chooser, confirmer, rec, client))
	err := actionHomeTunnelList(cmd)
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
	}
	if len(confirmer.titles) != 0 {
		t.Errorf("menu confirmations = %v, want none: the CLI asks, naming the tunnel", confirmer.titles)
	}
	if len(rec.execs) != 1 {
		t.Fatalf("executions = %+v, want exactly the delete", rec.execs)
	}
	exec := rec.execs[0]
	if !slices.Equal(exec.args, []string{"tunnel", "delete", "tun_1"}) || !exec.wait {
		t.Errorf("delete execution = %+v, want [tunnel delete tun_1] with --wait", exec)
	}
	if exec.confirming != true {
		t.Errorf("delete marker = %v, want true (confirming runner so the CLI asks in the TUI)", exec.confirming)
	}
}

func TestCovR2HomeBTunnelListResumePausedTunnel(t *testing.T) {
	rec := &covR2HomeBRecorder{}
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		covR2HomeBWriteData(w, api.TunnelPage{Items: []api.Tunnel{covR2HomeBTunnel("paused")}, Total: 1})
	})
	chooser := &covR2HomeBChooser{t: t, steps: []covR2HomeBStep{
		{pick: "tun_1"},
		{pick: "resume"},
		{err: selector.ErrCanceled},
		{err: selector.ErrCanceled},
	}}
	confirmer := &covR2HomeBConfirmer{t: t, answers: []bool{true}}
	cmd := covR2HomeBCommand(covR2HomeBContext(t, chooser, confirmer, rec, client))
	err := actionHomeTunnelList(cmd)
	if !errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want selector.ErrCanceled (menu exit)", err)
	}
	if len(rec.execs) != 1 {
		t.Fatalf("executions = %+v, want exactly the confirmed resume", rec.execs)
	}
	exec := rec.execs[0]
	if !slices.Equal(exec.args, []string{"tunnel", "resume", "tun_1"}) || !exec.wait {
		t.Errorf("resume execution = %+v, want [tunnel resume tun_1] with --wait", exec)
	}
	if !slices.Equal(confirmer.titles, []string{"Resume tunnel demo?"}) {
		t.Errorf("confirm titles = %v", confirmer.titles)
	}
	if len(chooser.offers) != 4 {
		t.Fatalf("choose calls = %d, want 4 (list, resume, actions, list)", len(chooser.offers))
	}
	covR2HomeBAssertIDs(t, "actions for paused tunnel", chooser.offers[1],
		[]string{"status", "route", "domain", "logs", "resume", "delete"})
	covR2HomeBAssertIDs(t, "actions after resume", chooser.offers[2],
		[]string{"status", "route", "domain", "logs", "pause", "delete"})
}
