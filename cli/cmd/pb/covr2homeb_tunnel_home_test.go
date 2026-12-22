package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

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

// inventoryScript runs a tunnel's routes or domains screen against pages the server gives by cursor.
func inventoryScript(t *testing.T, kind string, script *menuScript, page func(cursor string) any) error {
	t.Helper()
	script.t = t
	client := tunnelSelectorTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		covR2HomeBWriteData(w, page(r.URL.Query().Get("cursor")))
	})
	return actionHomeTunnelInventory(script.command(t.Context()), client, "tun_1", kind)
}

// The only domain or route opens its details at once: a list of one would say no more.
func TestTunnelInventoryShowsTheOnlyRowAtOnce(t *testing.T) {
	for kind, page := range map[string]any{
		"domain": api.TunnelDomainPage{Items: []api.TunnelDomain{covR2HomeBDomain()}},
		"route":  api.TunnelRoutePage{Items: []api.TunnelRoute{covR2HomeBRoute()}},
	} {
		script := &menuScript{}
		if err := inventoryScript(t, kind, script, func(string) any { return page }); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"domain": "ready · certificate ready\nDNS target: edge.example.test\nID: domain_1",
			"route":  "http · active · http://127.0.0.1:8080\nID: route_1\nHost match: catch_all ",
		}[kind]
		if len(script.menus) != 0 || !slices.Equal(script.texts, []string{want}) {
			t.Errorf("%s: menus %v, shown %q, want %q", kind, script.titles, script.texts, want)
		}
	}
}

func TestTunnelInventoryListsPagesAndSaysHowToAdd(t *testing.T) {
	second := covR2HomeBDomain()
	second.ID = "domain_2"
	script := &menuScript{steps: []menuStep{{pick: "domain_2"}}}
	wantCanceled(t, inventoryScript(t, "domain", script, func(string) any {
		return api.TunnelDomainPage{Items: []api.TunnelDomain{covR2HomeBDomain(), second}}
	}))
	if len(script.texts) != 1 || !strings.Contains(script.texts[0], "ID: domain_2") {
		t.Errorf("shown %q", script.texts)
	}
	script = &menuScript{}
	wantCanceled(t, inventoryScript(t, "route", script, func(string) any { return api.TunnelRoutePage{} }))
	if len(script.menus[0].Items) != 0 || !strings.Contains(script.menus[0].Empty, "pb tunnel route add") {
		t.Errorf("without routes the screen says %q", script.menus[0].Empty)
	}
}

func TestTunnelInventoryPaginationGuard(t *testing.T) {
	var cursors []string
	script := &menuScript{steps: []menuStep{{pick: "domain_1", key: "right"}, {pick: "domain_1", key: "right"}}}
	err := inventoryScript(t, "domain", script, func(cursor string) any {
		cursors = append(cursors, cursor)
		return api.TunnelDomainPage{Items: []api.TunnelDomain{covR2HomeBDomain()}, NextCursor: "cursor_2"} // the server repeats the cursor
	})
	if err == nil || err.Error() != "tunnel pagination did not advance" {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(cursors, []string{"", "cursor_2"}) || len(script.menus) != 2 || len(script.menus[1].Keys) != 3 {
		t.Errorf("cursors %q, menus %v", cursors, script.titles)
	}
}
