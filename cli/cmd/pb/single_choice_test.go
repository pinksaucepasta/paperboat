package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/spf13/cobra"
)

// singleChoice says what is wrong with a menu that offers one thing to do, or nothing without saying why.
func singleChoice(options selector.Options) string {
	keys := 0
	for _, key := range options.Keys {
		if key.Action != "refresh" {
			keys++
		}
	}
	switch {
	case len(options.Items) == 0 && options.Empty == "":
		return "is empty and does not say why"
	case len(options.Items) == 1 && keys == 0 && options.Typed == nil:
		return "offers only " + options.Items[0].ID
	}
	return ""
}

// emptyAccountServer answers every list with nothing, except for the paths in data.
func emptyAccountServer(t *testing.T, data map[string]any) *api.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value, ok := data[r.URL.Path]
		if !ok {
			value = []any{}
		}
		if rows, list := value.([]any); list {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			value = map[string]any{"items": rows, "sessions": rows, "requests": rows, "total": len(rows), "pagination": map[string]any{"limit": limit, "offset": 0, "total": len(rows), "next_offset": nil}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
	}))
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
}

// A screen with one thing to do does it, and one with nothing to do says why. Every screen is opened in the states that
// leave the least on it.
func TestNoScreenOffersASingleChoice(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	online, second := testMachine("m_one", "homelab", true), testMachine("m_two", "office", true)
	online.CanManage, second.CanManage = true, true
	stranger := testMachine("m_theirs", "theirs", true)
	stranger.Permissions = []string{"nothing"}
	reachOnly := stranger
	reachOnly.Reach = &api.MachineReach{Ports: "22"}
	subnet := api.Service{ID: "svc_lan", Kind: machineservices.KindSubnet, Name: "lan", MachineAlias: "homelab", Target: "192.168.1.0/24"}
	team := api.Team{TeamID: "team_1", Name: "Alpha", MyRole: "owner", MemberCount: 1}
	me := api.TeamMember{AccountID: "acct_1", DisplayName: "Ana", Role: "owner", Active: true}
	closed := api.TerminalSession{ID: "s1", Name: "default", State: "closed", IsDefault: true}
	for name, test := range map[string]struct {
		machines []api.UserMachine
		data     map[string]any
		open     func(*cobra.Command, *api.Client) error
		first    string // the first thing shown: a menu's title, a question's, or nothing
	}{
		"services, one machine":   {[]api.UserMachine{online}, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeServices(c) }, "Publish through homelab"},
		"services, two machines":  {[]api.UserMachine{online, second}, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeServices(c) }, "Publish through which machine?"},
		"services, no machine":    {nil, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeServices(c) }, "Publish through which machine?"},
		"hosts of a subnet, none": {nil, nil, func(c *cobra.Command, client *api.Client) error { return actionSubnetHosts(c, client, subnet) }, "Address in 192.168.1.0/24"},
		"teams, none":             {nil, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeTeams(c) }, "Teams"},
		"teams, one":              {nil, map[string]any{"/v1/teams": []api.Team{team}}, func(c *cobra.Command, _ *api.Client) error { return actionHomeTeams(c) }, "Alpha"},
		"members, only me":        {nil, map[string]any{"/v1/teams/team_1/members": []any{me}}, func(c *cobra.Command, _ *api.Client) error { return actionHomeMembers(c, team) }, "Alpha members"},
		"inbox, none":             {nil, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeInbox(c) }, "Team Inbox"},
		"invitations, none":       {nil, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeInvitations(c) }, "Invitations"},
		"sessions, none":          {[]api.UserMachine{online}, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeSessions(c) }, "Sessions"},
		"session, closed": {nil, nil, func(c *cobra.Command, _ *api.Client) error {
			return actionHomeSessionActions(c, environmentTarget{id: "m_one", name: "homelab"}, api.TerminalSession{ID: "s1", Name: "deploy", State: "closed"})
		}, "deploy"},
		"sent files, no machine": {nil, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeSentFiles(c) }, "Sent files"},
		"send, no machine":       {nil, nil, func(c *cobra.Command, _ *api.Client) error { _, err := chooseReceiver(c); return err }, "Send to which machine?"},
		"connect, no machine": {nil, nil, func(c *cobra.Command, _ *api.Client) error {
			_, err := chooseTerminalMachine(c, "Connect to")
			return err
		}, "Connect to"},
		"connect, one machine": {[]api.UserMachine{online}, nil, func(c *cobra.Command, _ *api.Client) error {
			_, err := chooseTerminalMachine(c, "Connect to")
			return err
		}, ""},
		"machines, none":            {nil, nil, func(c *cobra.Command, _ *api.Client) error { return actionHomeMachines(c) }, "Machines"},
		"machine without any right": {nil, nil, func(c *cobra.Command, client *api.Client) error { return machineMenu(c, client, stranger) }, "theirs"},
		"machine to reach only":     {nil, nil, func(c *cobra.Command, client *api.Client) error { return machineMenu(c, client, reachOnly) }, "theirs"},
		"share, nothing to share yet": {nil, nil, func(c *cobra.Command, _ *api.Client) error {
			c.Context().Value(homeDataKey{}).(*homeData).keepRows("share", shareData{filters: url.Values{}})
			return actionShare(c)
		}, "Share another port"},
		"home, signed out": {nil, nil, func(c *cobra.Command, _ *api.Client) error {
			_, err := homeDependenciesOf(c.Context()).menu(homeMenu(c, &homeData{command: c, view: homeView{loaded: true, err: config.ErrNoCredentials}}, false, ""))
			return err
		}, ""},
		"layout, last hidden item": {nil, nil, func(c *cobra.Command, _ *api.Client) error {
			_, err := editPreferenceOrder(c, "Pinned shortcuts", []string{"mac"}, nil, nil, nil)
			return err
		}, "Pinned shortcuts"},
	} {
		t.Run(name, func(t *testing.T) {
			script := &menuScript{t: t, cancelAnswers: true, output: func([]string) (string, error) { return `{"state":"done","items":[]}`, nil }}
			command := script.command(t.Context())
			if err := addConfigFlag(t, command); err != nil {
				t.Fatal(err)
			}
			data := map[string]any{"/v1/me": map[string]any{"id": "acct_1"}, "/v1/teams": []api.Team{}, "/v1/favorites": []api.Favorite{}}
			for path, value := range test.data {
				data[path] = value
			}
			client := emptyAccountServer(t, data)
			backend := func(*cobra.Command) (*api.Client, error) { return client, nil }
			temporary := defaultPreviewDependencies()
			temporary.client = backend
			command.SetContext(context.WithValue(command.Context(), previewDependenciesKey{}, temporary))
			command.SetContext(withTunnelDependencies(command.Context(), func(d *tunnelDependencies) { d.client = backend }))
			command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) { d.backend = backend }))
			view := homeView{loaded: true, favorites: favoriteSet{}, machines: test.machines}
			command.SetContext(context.WithValue(command.Context(), homeDataKey{}, &homeData{command: command, client: client, view: view}))
			if err := test.open(command, client); err != nil && !interactiveCanceled(err) {
				t.Fatal(err)
			}
			for _, menu := range script.menus {
				if problem := singleChoice(menu); problem != "" {
					t.Errorf("%q %s", menu.Title, problem)
				}
			}
			first := ""
			if opened := append(script.titles, script.asked...); len(opened) > 0 {
				first = opened[0]
			}
			if first != test.first {
				t.Errorf("opens %q, want %q", first, test.first)
			}
		})
	}
	// The rows of the screens that are a plain list of rows.
	for name, items := range map[string][]selector.Item{
		"exit node, none offered":       exitItems(nil, exitnode.Status{State: exitnode.Off}, ""),
		"exit node, this computer":      exitItems(nil, exitnode.Status{State: exitnode.Off}, "self"),
		"exit node, in use but gone":    exitItems(nil, exitnode.Status{State: exitnode.NotAllowed, MachineID: "m1", Machine: "homelab"}, ""),
		"service without a right to it": serviceMenuItems(api.Service{Kind: machineservices.KindHost, Address: "127.100.128.5", FQDN: "nas.homelab.example.test"}),
		"link of another computer":      linkItems(shareLink{temporary: true, url: "https://a.example.test"}),
		"session of a teammate":         homeSessionActions(api.TerminalSession{State: "running"}),
		"machine offline":               machineHomeActions(api.UserMachine{CanManage: true}),
		"variables, no machine":         environmentVariableScopePickerItemsFor(nil, "team_1"),
	} {
		if len(items) == 1 {
			t.Errorf("%s offers only %s", name, items[0].ID)
		}
	}
	if items := homeSessionActions(closed); len(items) != 1 { // pickIn takes it at once
		t.Errorf("a closed default session offers %v", itemIDs(items))
	}
}

// Going back from a step that was opened instead of a page with one choice leaves that page as well, and what was
// known shows at once the next time.
func TestSkippedPageIsNotOpenedOnTheWayBack(t *testing.T) {
	services := []api.Service{{ID: "publish"}}
	loads, taken := 0, 0
	script := &menuScript{t: t}
	command := script.command(t.Context())
	command.SetContext(context.WithValue(command.Context(), homeDataKey{}, &homeData{command: command}))
	screen := listScreen[[]api.Service]{
		id: "x", title: "Services", pick: true,
		load: func(ctx context.Context) ([]api.Service, error) { loads++; return services, nil },
		menu: func(rows []api.Service) selector.Options {
			items := []selector.Item{}
			for _, row := range rows {
				items = append(items, selector.Item{ID: row.ID, Title: row.ID})
			}
			return selector.Options{Title: "Services", Items: items}
		},
		act: func([]api.Service, selector.Result) error { taken++; return selector.ErrCanceled },
	}
	wantCanceled(t, screen.run(command))
	if taken != 1 || len(script.menus) != 0 {
		t.Fatalf("taken %d times, menus %v", taken, script.titles)
	}
	services = []api.Service{{ID: "a"}, {ID: "b"}}
	wantCanceled(t, screen.run(command)) // one row was known: it asks whether that is still so
	loads = 0
	services = append(services, api.Service{ID: "c"})
	wantCanceled(t, screen.run(command))
	if last := script.menus[len(script.menus)-1]; loads != 1 || !last.RefreshNow || len(last.Items) != 3 {
		t.Fatalf("a known list was loaded %d times before it showed, rows %v", loads, itemIDs(last.Items))
	}
	failing := screen
	failing.load = func(context.Context) ([]api.Service, error) { return nil, errors.New("offline") }
	wantCanceled(t, failing.run(command))
	if last := script.menus[len(script.menus)-1]; len(last.Items) != 3 {
		t.Fatalf("known rows were lost when Paperboat could not be reached: %v", itemIDs(last.Items))
	}
}

func TestFailedLoadIsOfferedAgain(t *testing.T) {
	script := &menuScript{t: t}
	command := script.command(t.Context())
	tries, offered := 0, 0
	command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) {
		d.loadFailed = func(_ *cobra.Command, title string, err error) error {
			offered++
			if title != "Services" || !strings.Contains(err.Error(), "offline") {
				t.Errorf("the page says %q: %v", title, err)
			}
			return nil
		}
	}))
	value, err := homeLoad(command, "Services", "Loading services", func(context.Context) (int, error) {
		if tries++; tries < 3 {
			return 0, errors.New("offline")
		}
		return 7, nil
	})
	if value != 7 || err != nil || offered != 2 {
		t.Fatalf("value %d, err %v, offered %d times", value, err, offered)
	}
}

func addConfigFlag(t *testing.T, command *cobra.Command) error {
	command.Flags().String("config", "", "")
	command.Flags().String("server", "", "")
	return command.Flags().Set("config", filepath.Join(t.TempDir(), "config.json"))
}
