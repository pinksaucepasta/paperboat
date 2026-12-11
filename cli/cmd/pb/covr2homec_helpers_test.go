package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// covR2HomeCAPI serves the team and invitation list endpoints of the fake
// backend and records every request URI it receives.
type covR2HomeCAPI struct {
	mu          sync.Mutex
	teams       []api.Team
	invitations []api.TeamInvitation
	failTeams   bool
	paths       []string
}

func (f *covR2HomeCAPI) client(t *testing.T) *api.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		teams, invitations, failTeams := f.teams, f.invitations, f.failTeams
		f.mu.Unlock()
		isInvitations := r.URL.Path == "/v1/team-invitations" ||
			(strings.HasPrefix(r.URL.Path, "/v1/teams/") && strings.HasSuffix(r.URL.Path, "/invitations"))
		switch {
		case r.URL.Path == "/v1/teams":
			if failTeams {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": teams})
		case isInvitations:
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 {
				limit = 200
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			items := invitations
			if items == nil {
				items = []api.TeamInvitation{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"items":      items,
				"pagination": map[string]any{"limit": limit, "offset": offset, "total": len(items), "next_offset": nil},
			}})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
}

func (f *covR2HomeCAPI) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

// pathNames is the recorded request paths without their query strings.
func (f *covR2HomeCAPI) pathNames() []string {
	recorded := f.recorded()
	names := make([]string, 0, len(recorded))
	for _, path := range recorded {
		names = append(names, strings.SplitN(path, "?", 2)[0])
	}
	return names
}

func (f *covR2HomeCAPI) countPrefix(prefix string) int {
	count := 0
	for _, path := range f.recorded() {
		if strings.HasPrefix(path, prefix) {
			count++
		}
	}
	return count
}

// covR2HomeCScript plays back scripted menu choices, item choices,
// confirmations and text answers, recording what each menu was offered.
type covR2HomeCReply struct {
	pick string
	err  error
}

type covR2HomeCConfirmReply struct {
	yes bool
	err error
}

type covR2HomeCTextReply struct {
	value string
	err   error
}

type covR2HomeCScript struct {
	t *testing.T

	actions      []covR2HomeCReply
	actionPos    int
	actionTitles []string
	actionItems  [][]selector.Item

	chooses       []covR2HomeCReply
	choosePos     int
	chooseTitles  []string
	chooseItems   [][]selector.Item
	chooseEmpties []string

	confirms            []covR2HomeCConfirmReply
	confirmPos          int
	confirmTitles       []string
	confirmDescriptions []string

	texts      []covR2HomeCTextReply
	textPos    int
	textTitles []string
}

func covR2HomeCIDs(items []selector.Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func covR2HomeCPick(items []selector.Item, reply covR2HomeCReply) (selector.Item, bool) {
	if reply.err != nil {
		return selector.Item{}, false
	}
	for _, item := range items {
		if item.ID == reply.pick {
			return item, true
		}
	}
	return selector.Item{}, false
}

func (s *covR2HomeCScript) chooseAction(_ *cobra.Command, title string, items []selector.Item) (selector.Item, error) {
	s.actionTitles = append(s.actionTitles, title)
	s.actionItems = append(s.actionItems, append([]selector.Item(nil), items...))
	if s.actionPos >= len(s.actions) {
		s.t.Errorf("unexpected action choice for %q with ids %v", title, covR2HomeCIDs(items))
		return selector.Item{}, selector.ErrCanceled
	}
	reply := s.actions[s.actionPos]
	s.actionPos++
	if reply.err != nil {
		return selector.Item{}, reply.err
	}
	if item, ok := covR2HomeCPick(items, reply); ok {
		return item, nil
	}
	s.t.Errorf("action choice %q: scripted pick %q not offered in %v", title, reply.pick, covR2HomeCIDs(items))
	return selector.Item{}, selector.ErrCanceled
}

func (s *covR2HomeCScript) chooseItem(options selector.Options) (selector.Item, error) {
	s.chooseTitles = append(s.chooseTitles, options.Title)
	s.chooseItems = append(s.chooseItems, append([]selector.Item(nil), options.Items...))
	s.chooseEmpties = append(s.chooseEmpties, options.Empty)
	if s.choosePos >= len(s.chooses) {
		s.t.Errorf("unexpected item choice for %q with ids %v", options.Title, covR2HomeCIDs(options.Items))
		return selector.Item{}, selector.ErrCanceled
	}
	reply := s.chooses[s.choosePos]
	s.choosePos++
	if reply.err != nil {
		return selector.Item{}, reply.err
	}
	if item, ok := covR2HomeCPick(options.Items, reply); ok {
		return item, nil
	}
	s.t.Errorf("item choice %q: scripted pick %q not offered in %v", options.Title, reply.pick, covR2HomeCIDs(options.Items))
	return selector.Item{}, selector.ErrCanceled
}

func (s *covR2HomeCScript) confirm(options prompt.ConfirmOptions) (bool, error) {
	s.confirmTitles = append(s.confirmTitles, options.Title)
	s.confirmDescriptions = append(s.confirmDescriptions, options.Description)
	if s.confirmPos >= len(s.confirms) {
		s.t.Errorf("unexpected confirmation %q", options.Title)
		return false, prompt.ErrCanceled
	}
	reply := s.confirms[s.confirmPos]
	s.confirmPos++
	return reply.yes, reply.err
}

func (s *covR2HomeCScript) text(options prompt.TextOptions) (string, error) {
	s.textTitles = append(s.textTitles, options.Title)
	if s.textPos >= len(s.texts) {
		s.t.Errorf("unexpected text prompt %q", options.Title)
		return "", prompt.ErrCanceled
	}
	reply := s.texts[s.textPos]
	s.textPos++
	return reply.value, reply.err
}

// covR2HomeCChild is the fake command tree runHomeResult executes: one team
// command recording its argv and confirmation marker, plus a viewer recorder.
type covR2HomeCExec struct {
	args       []string
	confirming any
}

type covR2HomeCChild struct {
	errs  []error
	execs []covR2HomeCExec
	shown []string
}

func (c *covR2HomeCChild) newRoot() *cobra.Command {
	root := &cobra.Command{Use: "pb", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("no-customization", false, "")
	team := &cobra.Command{Use: "team", SilenceErrors: true, SilenceUsage: true, DisableFlagParsing: true, Args: cobra.ArbitraryArgs, RunE: func(cmd *cobra.Command, args []string) error {
		c.execs = append(c.execs, covR2HomeCExec{
			args:       append([]string{"team"}, args...),
			confirming: cmd.Context().Value(homeInteractiveConfirmation{}),
		})
		if len(c.errs) > 0 {
			err := c.errs[0]
			c.errs = c.errs[1:]
			return err
		}
		return nil
	}}
	root.AddCommand(team)
	return root
}

func (c *covR2HomeCChild) showText(_ *cobra.Command, _, content string) error {
	c.shown = append(c.shown, content)
	return nil
}

func covR2HomeCAssertRuns(t *testing.T, child *covR2HomeCChild, want [][]string) {
	t.Helper()
	if len(child.execs) != len(want) {
		t.Fatalf("child runs = %v, want %v", child.execs, want)
	}
	for i := range want {
		if !slices.Equal(child.execs[i].args, want[i]) {
			t.Errorf("child run %d args = %v, want %v", i, child.execs[i].args, want[i])
		}
	}
}

func covR2HomeCLoading(command *cobra.Command, _ string, _ string, work func(context.Context) error) error {
	return work(command.Context())
}

func covR2HomeCParent(t *testing.T, client *api.Client, script *covR2HomeCScript, child *covR2HomeCChild) *cobra.Command {
	t.Helper()
	return covR2HomeCParentWithBackend(t, func(*cobra.Command) (*api.Client, error) { return client, nil }, script, child)
}

func covR2HomeCParentWithBackend(t *testing.T, backend func(*cobra.Command) (*api.Client, error), script *covR2HomeCScript, child *covR2HomeCChild) *cobra.Command {
	t.Helper()
	ctx := withHomeDependencies(t.Context(), func(d *homeDependencies) {
		d.backend = backend
		d.choose = script.chooseAction
		d.chooseItem = script.chooseItem
		d.confirm = script.confirm
		d.promptText = script.text
		d.loading = covR2HomeCLoading
		if child != nil {
			d.newRoot = child.newRoot
			d.showText = child.showText
		}
	})
	parent := &cobra.Command{Use: "pb"}
	parent.SetContext(ctx)
	parent.Flags().Bool("no-customization", true, "")
	parent.SetOut(&bytes.Buffer{})
	parent.SetErr(&bytes.Buffer{})
	return parent
}
