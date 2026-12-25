package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/spf13/cobra"
)

func listed(emails ...string) api.ViewerPolicy {
	return api.ViewerPolicy{Configured: true, Generation: 4, Audience: api.ViewerAudienceSpecificEmails, AllowedEmails: emails}
}

// Adding and removing people never opens a link further than it is.
func TestChangingWhoCanOpenALink(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		free        bool
		saved       api.ViewerPolicy
		add, remove []string
		audience    string
		people      []string
		refusal     string
	}{
		{"add on Free", "public", true, api.ViewerPolicy{}, []string{"a@example.test"}, nil, "specific_emails", []string{"a@example.test"}, ""},
		{"add keeps the others", "private", false, listed("a@example.test"), []string{"b@example.test", "a@example.test"}, nil, "specific_emails", []string{"a@example.test", "b@example.test"}, ""},
		{"remove", "private", false, listed("a@example.test", "b@example.test"), nil, []string{"a@example.test"}, "specific_emails", []string{"b@example.test"}, ""},
		{"remove the last", "private", false, listed("a@example.test"), nil, []string{"a@example.test"}, "owner", nil, ""},
		{"remove the last on Free", "public", true, listed("a@example.test"), nil, []string{"a@example.test"}, "owner", nil, ""},
		{"remove the last of a public link", "public", false, listed("a@example.test"), nil, []string{"a@example.test"}, "", nil, "last person"},
		{"remove a stranger", "private", false, listed("a@example.test"), nil, []string{"x@example.test"}, "", nil, "not on the list"},
		{"limit a public link", "public", false, api.ViewerPolicy{}, []string{"a@example.test"}, nil, "specific_emails", []string{"a@example.test"}, ""},
		{"team", "team", false, api.ViewerPolicy{}, []string{"a@example.test"}, nil, "", nil, "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			access := linkAccess{ID: "tunnel_1", AccessMode: tc.mode, SignIn: tc.free}
			access.setPolicy(tc.saved)
			input, err := access.withPeople(tc.add, tc.remove)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("err = %v, want %q", err, tc.refusal)
				}
				return
			}
			if err != nil || input.Audience != tc.audience || !reflect.DeepEqual(input.AllowedEmails, tc.people) || input.ExpectedGeneration != tc.saved.Generation {
				t.Fatalf("input = %+v, err = %v", input, err)
			}
		})
	}
}

func TestWhoCanOpenALinkIsSaidPlainly(t *testing.T) {
	for want, access := range map[string]linkAccess{
		"anyone with the link":                                  {AccessMode: "public"},
		"only you":                                              {AccessMode: "private"},
		"teammates you grant access":                            {AccessMode: "team"},
		"open it: only you":                                     {AccessMode: "public", SignIn: true},
		"you, a@example.test, after signing in":                 {AccessMode: "public", SignIn: true, People: []string{"a@example.test"}, policy: listed("a@example.test")},
		"you, a@example.test, after":                            {AccessMode: "private", People: []string{"a@example.test"}, policy: listed("a@example.test")},
		"open it: its owner, and whoever an access rule allows": {AccessMode: "private", Rules: true},
		"you, b@example.test, after ":                           {AccessMode: "public", People: []string{"b@example.test"}, policy: listed("b@example.test")},
	} {
		if got := access.text(); !strings.Contains(got, want) {
			t.Errorf("%+v: %q, want %q", access, got, want)
		}
	}
	for want, line := range map[string]string{
		"pb tunnel access tunnel_1 --allow": whoCanOpenLine("tunnel_1", "public", "signin_required_free", false),
		"anyone with the link":              whoCanOpenLine("tunnel_1", "public", "public", false),
		"only you":                          whoCanOpenLine("web", "private", "private", false),
		"open it: its owner, and whoever an access rule allows": whoCanOpenLine("web", "private", "private", true),
	} {
		if !strings.Contains(line, want) {
			t.Errorf("%q does not say %q", line, want)
		}
	}
}

// A team's private tunnel is open to whoever an access rule allows until it has a list, also an empty one.
func TestASavedListEndsWhatAccessRulesAllow(t *testing.T) {
	access := linkAccess{AccessMode: "private", Rules: true}
	access.setPolicy(api.ViewerPolicy{})
	if got := access.text(); got != "Who can open it: "+openToRules {
		t.Errorf("without a list: %q", got)
	}
	access.setPolicy(api.ViewerPolicy{Configured: true, Audience: "owner"})
	if got := access.text(); got != "Who can open it: only you" {
		t.Errorf("with a list that ended: %q", got)
	}
}

// pb tunnel access --allow saves the person on top of the list the server holds, and a list saved meanwhile is read again.
func TestAccessCommandAddsAPersonToTheSavedList(t *testing.T) {
	tunnel := validCommandTunnel()
	tunnel.Protocols = []string{"http"}
	puts, gets := []api.ViewerPolicyInput{}, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(value any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": value}) }
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut:
			var in api.ViewerPolicyInput
			_ = json.NewDecoder(r.Body).Decode(&in)
			puts = append(puts, in)
			if len(puts) == 1 {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"viewer_policy_conflict","message":"changed"}}`))
				return
			}
			answer(api.ViewerPolicy{Configured: true, Generation: 6, Audience: in.Audience, AllowedEmails: in.AllowedEmails})
		case strings.HasPrefix(r.URL.Path, "/v1/browser-access/policies/tunnel/tun_1"):
			gets++
			answer(api.ViewerPolicy{Configured: true, Generation: int64(3 + gets), Audience: "specific_emails", AllowedEmails: []string{"a@example.test", "b@example.test"}[:gets]})
		default:
			w.Header().Set("ETag", tunnel.ETag)
			answer(tunnel)
		}
	}))
	defer server.Close()
	command := linkAccessCommand()
	command.SetContext(withTunnelDependencies(t.Context(), func(d *tunnelDependencies) {
		d.client = func(*cobra.Command) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
		}
		d.resolve = func(context.Context, *api.Client, string) (string, error) { return tunnel.ID, nil }
	}))
	var out strings.Builder
	command.SetOut(&out)
	command.SetArgs([]string{"tun_1", "--allow", "c@example.test"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	want := []string{"a@example.test", "b@example.test", "c@example.test"}
	if len(puts) != 2 || !reflect.DeepEqual(puts[1].AllowedEmails, want) || puts[1].ExpectedGeneration != 5 {
		t.Fatalf("saves = %+v", puts)
	}
	if !strings.Contains(out.String(), strings.Join(want, ", ")) {
		t.Fatalf("output = %q", out.String())
	}
}

// Naming who can open a link always tells the server, also when that is its mode already: the server ends the list of
// people with it. A choice that cannot be meant is refused before anything changes.
func TestAccessCommandNamingAModeEndsTheList(t *testing.T) {
	run := func(args ...string) (writes []string, out string, err error) {
		tunnel, saved := validCommandTunnel(), listed("a@example.test")
		tunnel.Protocols = []string{"http"}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer := func(value any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": value}) }
			w.Header().Set("Content-Type", "application/json")
			var body struct {
				AccessMode    string   `json:"access_mode"`
				Audience      string   `json:"audience"`
				AllowedEmails []string `json:"allowed_emails"`
			}
			if r.Method != http.MethodGet {
				_ = json.NewDecoder(r.Body).Decode(&body)
				writes = append(writes, strings.TrimSpace(r.Method+" "+body.AccessMode+body.Audience+" "+strings.Join(body.AllowedEmails, ",")))
			}
			switch {
			case r.Method == http.MethodPut:
				saved = listed(body.AllowedEmails...)
				answer(saved)
			case strings.HasPrefix(r.URL.Path, "/v1/browser-access/policies/tunnel/tun_1"):
				answer(saved)
			case r.Method == http.MethodPatch:
				tunnel.AccessMode = body.AccessMode
				saved = api.ViewerPolicy{Configured: true, Generation: 5, Audience: "owner"}
				operation := validCommandOperation("tunnel", tunnel.ID)
				operation.State, operation.Phase, operation.Progress = "succeeded", "ready", 100
				w.Header().Set("ETag", tunnel.ETag)
				answer(api.TunnelMutation{Tunnel: tunnel, Operation: operation})
			default:
				w.Header().Set("ETag", tunnel.ETag)
				answer(tunnel)
			}
		}))
		defer server.Close()
		command := linkAccessCommand()
		command.SetContext(withTunnelDependencies(t.Context(), func(d *tunnelDependencies) {
			d.client = func(*cobra.Command) (*api.Client, error) {
				return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
			}
			d.resolve = func(context.Context, *api.Client, string) (string, error) { return tunnel.ID, nil }
		}))
		var output strings.Builder
		command.SetOut(&output)
		command.SetArgs(append([]string{"tun_1"}, args...))
		err = command.Execute()
		return writes, output.String(), err
	}
	for _, tc := range []struct{ args, writes, out string }{
		{"private", "PATCH private", "Who can open it: only you"},
		{"private --allow b@example.test", "PATCH private, PUT specific_emails b@example.test", "you, b@example.test, after signing in"},
	} {
		writes, out, err := run(strings.Fields(tc.args)...)
		if err != nil || strings.Join(writes, ", ") != tc.writes || !strings.Contains(out, tc.out) || strings.Contains(out, "a@example.test") {
			t.Errorf("%s: wrote %q, said %q, %v", tc.args, writes, out, err)
		}
	}
	for _, args := range []string{"public --allow b@example.test", "private --remove a@example.test", "team --allow b@example.test"} {
		if writes, _, err := run(strings.Fields(args)...); err == nil || len(writes) != 0 {
			t.Errorf("%s: wrote %q, %v; want a refusal before any change", args, writes, err)
		}
	}
}

// The server shows a tunnel's list to a person only: with an API token pb still closes the tunnel, and says what it cannot
// see. Changing people is refused before anything changes.
func TestAccessCommandWithAnAPITokenClosesButSeesNoPeople(t *testing.T) {
	for _, tc := range []struct{ mode, args, writes, out, refusal string }{
		{"public", "tun_1", "", "you and the 2 on its list", ""},
		{"public", "tun_1 private", "PATCH", "Who can open it: only you", ""},
		{"public", "tun_1 private --allow a@example.test", "", "", "signed-in person"},
		{"team", "tun_1 private", "PATCH", "Who can open it: only you", ""},
		{"team", "tun_1 private --allow a@example.test", "", "", "signed-in person"},
	} {
		tunnel, people, writes := validCommandTunnel(), 2, []string{}
		tunnel.AccessMode, tunnel.Protocols, tunnel.AllowedViewers = tc.mode, []string{"http"}, &people
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer := func(value any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": value}) }
			w.Header().Set("Content-Type", "application/json")
			if r.Method != http.MethodGet {
				writes = append(writes, r.Method)
			}
			w.Header().Set("ETag", tunnel.ETag)
			switch {
			case strings.HasPrefix(r.URL.Path, "/v1/browser-access/policies/"):
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"viewer_policy_needs_person","message":"Only a signed-in person can see it."}}`))
			case r.Method == http.MethodPatch:
				people, tunnel.AccessMode = 0, "private"
				operation := validCommandOperation("tunnel", tunnel.ID)
				operation.State, operation.Phase, operation.Progress = "succeeded", "ready", 100
				answer(api.TunnelMutation{Tunnel: tunnel, Operation: operation})
			default:
				answer(tunnel)
			}
		}))
		command := linkAccessCommand()
		command.SetContext(withTunnelDependencies(t.Context(), func(d *tunnelDependencies) {
			d.client = func(*cobra.Command) (*api.Client, error) {
				return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
			}
			d.resolve = func(context.Context, *api.Client, string) (string, error) { return tunnel.ID, nil }
		}))
		var out strings.Builder
		command.SetOut(&out)
		command.SetArgs(strings.Fields(tc.args))
		err := command.Execute()
		server.Close()
		if (err != nil) != (tc.refusal != "") || err != nil && !strings.Contains(err.Error(), tc.refusal) || strings.Join(writes, " ") != tc.writes || !strings.Contains(out.String(), tc.out) {
			t.Errorf("%s, %s: %q, wrote %v, %v", tc.mode, tc.args, out.String(), writes, err)
		}
	}
}
