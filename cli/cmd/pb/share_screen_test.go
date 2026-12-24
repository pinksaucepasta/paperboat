package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

const testShareURL = "https://quiet-river-7.tunnel.example.test"

func shareOutput(t *testing.T) func([]string) (string, error) {
	return func(args []string) (string, error) {
		var value any
		switch {
		case args[0] == "tunnel" && args[1] != "create" && slices.Contains(args, "--json"):
			value = temporaryCommandLease("tunnel_1", "machine_cli", "session_cli", "local_lease", "http", "127.0.0.1:3000", "ready")
			access := "public"
			for _, mode := range []string{"private", "team"} {
				if slices.Contains(args, "--"+mode) {
					access = mode
				}
			}
			value.(leaseDocument)["access_mode"] = access
		case args[0] == "tunnel" && args[1] == "create":
			value = tunnelCreateOutput{Tunnel: api.Tunnel{ID: "tun_1", Name: args[2], AccessMode: "private", DesiredState: "active", StableEndpoint: "https://" + args[2] + ".example.test"}}
		default:
			return "", nil
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(data), nil
	}
}

func assertRuns(t *testing.T, got [][]string, want ...string) {
	t.Helper()
	lines := make([]string, 0, len(got))
	for _, args := range got {
		lines = append(lines, strings.Join(args, " "))
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("commands = %q, want %q", lines, want)
	}
}

// Sharing a port is one step: a link with the workspace's default access that is copied and says who can open it.
func TestSharingAPortTakesTheDefaultAccessAndIsCopied(t *testing.T) {
	script := &menuScript{t: t, output: shareOutput(t)}
	if err := shareTarget(script.command(t.Context()), "3000"); !errors.Is(err, selector.ErrCanceled) {
		t.Fatal(err)
	}
	assertRuns(t, script.runs, "tunnel 3000 --background --json")
	if !slices.Equal(script.copied, []string{testShareURL}) || !slices.Equal(script.titles, []string{testShareURL}) {
		t.Fatalf("copied %q, screens %q", script.copied, script.titles)
	}
	link := script.menus[0]
	if link.Items[0].ID != "copy" || !strings.Contains(link.Subtitle, "Who can open it: Anyone with the link") || !strings.Contains(link.Subtitle, "127.0.0.1:3000") {
		t.Fatalf("link screen = %+v", link)
	}
}

func TestShareOptionsAreOneScreen(t *testing.T) {
	for _, test := range []struct {
		name  string
		steps []menuStep
		names map[string]string
		want  string
	}{
		{"defaults", []menuStep{{pick: "submit"}}, nil, "tunnel 3000 --background --json"},
		{"team for half an hour", []menuStep{{cycle: []string{"access", "access", "lifetime"}, pick: "submit"}}, nil, "tunnel 3000 --background --ttl 30m --team --json"},
		{"only me", []menuStep{{cycle: []string{"access"}, pick: "submit"}}, nil, "tunnel 3000 --background --private --json"},
		{"anyone, chosen", []menuStep{{cycle: []string{"access", "access", "access"}, pick: "submit"}}, nil, "tunnel 3000 --background --public --json"},
		{"own duration", []menuStep{{typed: "45m", pick: "for:45m"}, {pick: "submit"}}, nil, "tunnel 3000 --background --ttl 45m --json"},
		{"live view", []menuStep{{cycle: []string{"lifetime", "lifetime", "lifetime", "lifetime", "lifetime"}, pick: "submit"}}, nil, "tunnel 3000"},
		{"permanent", []menuStep{{pick: "name"}, {pick: "submit"}}, map[string]string{"Name of the permanent address": "my-app"}, "tunnel create my-app --from http://127.0.0.1:3000 --json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := &menuScript{t: t, steps: test.steps, answers: test.names, output: shareOutput(t)}
			if err := shareWithOptions(script.command(t.Context()), "3000", policy.DefaultAccess{Tunnels: "public"}); err != nil && !errors.Is(err, selector.ErrCanceled) {
				t.Fatal(err)
			}
			assertRuns(t, script.runs, test.want)
		})
	}
}

// The form starts from the workspace's default, and only a choice is sent.
func TestShareFormShowsTheWorkspaceDefault(t *testing.T) {
	form := &shareForm{options: shareOptions{target: "3000"}, defaults: policy.DefaultAccess{Tunnels: "team"}}
	if form.access() != "team" || slices.Contains(form.options.args(), "--team") {
		t.Fatalf("temporary link: %q, %v", form.access(), form.options.args())
	}
	form.cycle("access", 1)
	if form.access() != "public" || !slices.Contains(form.options.args(), "--public") {
		t.Fatalf("after a choice: %q, %v", form.access(), form.options.args())
	}
	if who := (shareLink{access: "public", effective: tunnelv1.EffectiveAccessSignInFree}).who(); who != "Only me" {
		t.Fatalf("a public link on Free: %q", who)
	}
	for rules, want := range map[bool]string{false: "Only me", true: "Its owner, and whoever an access rule allows"} {
		tunnel := api.Tunnel{AccessMode: "private", EffectiveAccess: "private", OpenToAccessRules: rules}
		if who := tunnelShareLink(tunnel).who(); who != want {
			t.Errorf("a private link, open to access rules %v: %q, want %q", rules, who, want)
		}
	}
}

func TestShareFormRefusesBadValues(t *testing.T) {
	form := &shareForm{options: shareOptions{target: "3000", access: "private"}}
	for _, value := range []string{"25h", "0s", "-5m", "soon", ""} {
		if rows := form.typed(value); rows != nil {
			t.Errorf("%q was offered as a lifetime: %v", value, rows)
		}
	}
	script := &menuScript{t: t, answers: map[string]string{"Name of the permanent address": "bad name!"}}
	if err := form.askName(script.command(t.Context())); err == nil || form.options.name != "" {
		t.Fatalf("a bad name was taken: %q, %v", form.options.name, err)
	}
	for _, value := range []string{"0", "70000", "app", "/"} {
		if rows := shareTypedRows(value); rows != nil {
			t.Errorf("%q was offered as an app: %v", value, rows)
		}
	}
}

// A new lifetime or address is a new link: it is made first, then the old one stops.
func TestChangingATemporarysLifetimeReplacesItsLink(t *testing.T) {
	link := shareLink{temporary: true, id: "tunnel_old", url: "https://old.example.test", target: "http://127.0.0.1:3000", access: "private", here: true}
	script := &menuScript{t: t, output: shareOutput(t), steps: []menuStep{{pick: "change"}, {cycle: []string{"lifetime"}, pick: "submit"}}}
	if err := linkMenu(script.command(t.Context()), link); !errors.Is(err, selector.ErrCanceled) {
		t.Fatal(err)
	}
	assertRuns(t, script.runs, "tunnel http://127.0.0.1:3000 --background --ttl 30m --private --json", "tunnel delete tunnel_old")
	if last := script.titles[len(script.titles)-1]; last != testShareURL || !slices.Equal(script.copied, []string{testShareURL}) {
		t.Fatalf("screen %q, copied %q", last, script.copied)
	}
}

// Who can open a temporary tunnel changes in place, from any computer of its owner; another computer offers only that.
func TestChangingWhoCanOpenATemporaryKeepsItsLink(t *testing.T) {
	for _, here := range []bool{true, false} {
		asked := ""
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				AccessMode string `json:"access_mode"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			asked = r.Method + " " + r.URL.Path + " " + body.AccessMode
			lease := temporaryCommandLease("tunnel_old", "machine_cli", "session_cli", "local_lease", "http", "127.0.0.1:3000", "ready")
			lease["access_mode"] = "private" // as saved, until the PATCH
			if body.AccessMode != "" {
				lease["access_mode"] = body.AccessMode
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"ptv1:tunnel:dHVubmVsX29sZA:1"`)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": lease})
		}))
		link := shareLink{temporary: true, id: "tunnel_old", url: "https://old.example.test", target: "http://127.0.0.1:3000", access: "private", here: here}
		script := &menuScript{t: t, steps: []menuStep{{pick: "change"}, {cycle: []string{"access"}, pick: "submit"}}}
		ctx := withTunnelDependencies(t.Context(), func(d *tunnelDependencies) {
			d.client = func(*cobra.Command) (*api.Client, error) {
				return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
			}
		})
		if err := linkMenu(script.command(ctx), link); !errors.Is(err, selector.ErrCanceled) {
			t.Fatal(err)
		}
		server.Close()
		if asked != "PATCH /v1/tunnels/tunnel_old team" || len(script.runs) != 0 {
			t.Fatalf("here=%v: asked %q, ran %q", here, asked, script.runs)
		}
		if last := script.titles[len(script.titles)-1]; last != link.url {
			t.Fatalf("here=%v: the link became %q", here, last)
		}
		if ids := itemIDs(script.menus[1].Items); slices.Contains(ids, "lifetime") != here {
			t.Fatalf("here=%v: rows = %q", here, ids)
		}
	}
}

func TestStoppingALinkAsksFirst(t *testing.T) {
	link := shareLink{temporary: true, id: "tunnel_1", url: testShareURL}
	for _, yes := range []bool{false, true} {
		script := &menuScript{t: t, yes: yes, steps: []menuStep{{pick: "stop"}}}
		err := linkMenu(script.command(t.Context()), link)
		if yes && (err != nil || len(script.runs) != 1) || !yes && (len(script.runs) != 0 || len(script.titles) != 2) {
			t.Fatalf("yes=%v: err=%v runs=%v screens=%v", yes, err, script.runs, script.titles)
		}
	}
}

func TestTunnelLinkActions(t *testing.T) {
	link := shareLink{id: "tun_1", name: "demo", url: "https://demo.example.test", access: "private", state: "active"}
	script := &menuScript{t: t, yes: true, steps: []menuStep{{pick: "pause"}, {pick: "resume"}, {pick: "logs"}, {pick: "delete"}}}
	command := script.command(t.Context())
	if err := linkMenu(command, link); err != nil {
		t.Fatal(err)
	}
	assertRuns(t, script.runs, "tunnel pause tun_1 --wait", "tunnel resume tun_1 --wait", "tunnel logs tun_1", "tunnel delete tun_1 --wait")
	if !slices.Equal(script.asked, []string{"Pause demo?", "Resume demo?"}) { // the CLI asks before a delete
		t.Fatalf("questions = %q", script.asked)
	}
	for _, id := range []string{"status", "route", "domain", "logs", "pause", "delete", "change", "copy", "open"} {
		if !slices.Contains(itemIDs(script.menus[0].Items), id) {
			t.Errorf("tunnel menu lost %s", id)
		}
	}
}

// The menu lists apps and links together, loads more pages on request and never follows a repeated cursor.
func TestShareScreenPagesLinksAndFindsTheAppsOwnLink(t *testing.T) {
	var mu sync.Mutex
	requests := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path+"?"+r.URL.Query().Get("cursor"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		data := map[string]any{"items": []any{}, "total": 0}
		if r.URL.Path == "/v1/tunnels" {
			lease := temporaryCommandLease("tunnel_1", "machine_cli", "session_cli", "local_lease", "http", "127.0.0.1:3000", "ready")
			data = map[string]any{"items": []any{lease}, "next_cursor": "two", "total": 2}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	client := func(*cobra.Command) (*api.Client, error) {
		return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
	}
	deps := defaultTunnelDependencies()
	deps.client = client
	ctx := withTunnelDependencies(context.WithValue(t.Context(), tunnelDependenciesKey{}, deps), func(d *tunnelDependencies) { d.client = client })
	command := (&menuScript{t: t}).command(ctx)
	data := shareData{services: []machineservices.Service{{Port: 22}, {Port: 5432}, {Port: 3000}, {Port: 40123}}, names: map[uint16]string{3000: "node"}}
	if err := data.loadLinks(command.Context(), command, false); err != nil {
		t.Fatal(err)
	}
	if err := data.loadLinks(command.Context(), command, true); err == nil || err.Error() != "inventory pagination did not advance" {
		t.Fatalf("a repeated cursor gave %v", err)
	}
	if len(requests) != 4 { // one list and its next page, each with the workspace's default until that is known
		t.Fatalf("requests = %q", requests)
	}
	data.links[0].here = true
	items := data.items()
	if !slices.Equal(itemIDs(items), []string{"app:3000", "app:22", "app:5432", "app:40123", shareOther, "link:tunnel_1", "more"}) {
		t.Fatalf("rows = %v", itemIDs(items))
	}
	if items[0].Description != "node · shared: anyone with the link" || !items[1].Hidden || items[2].Hidden || !items[3].Hidden {
		t.Fatalf("app rows = %+v", items[:4])
	}
}

func TestShareLinkSaysWhatMatters(t *testing.T) {
	soon := time.Now().Add(90 * time.Minute)
	item := shareLink{temporary: true, id: "p", url: testShareURL, target: "http://127.0.0.1:3000", access: "team", state: "origin_unavailable", deadline: &soon}.item()
	if item.Title != "quiet-river-7.tunnel.example.test" || item.Description != "app not responding · port 3000 · Teammates you grant access · stops in 1h" {
		t.Fatalf("row = %+v", item)
	}
}
