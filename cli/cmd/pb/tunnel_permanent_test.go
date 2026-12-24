package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// permanentAPI is a server with one temporary tunnel that can be made permanent as tun_1.
type permanentAPI struct {
	mu        sync.Mutex
	requests  []string // method, path, If-Match generation and body of every change
	keys      []string
	target    string // scheme of the temporary tunnel's target
	conflicts int    // make-permanent calls answered with a stale generation first
	refusal   string // error code of make-permanent
	permanent bool   // the lease says it is lasting now
}

func permanentETag(generation int) string {
	return fmt.Sprintf(`"ptv1:tunnel:%s:%d"`, base64.RawURLEncoding.EncodeToString([]byte("prv_1")), generation)
}

func (a *permanentAPI) lease() leaseDocument {
	lease := temporaryCommandLease("prv_1", "machine_cli", "session_cli", "local_lease", "http", "127.0.0.1:3000", "ready")
	if a.target == "file" {
		lease["target"] = map[string]string{"scheme": "file", "address": "item_1"}
	}
	if a.permanent {
		lease["permanent"], lease["name"] = true, "web"
	}
	return lease
}

func (a *permanentAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	answer := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	refuse := func(code string) {
		answer(http.StatusConflict, map[string]any{"error": map[string]any{"code": code, "message": "server words"}})
	}
	generation := 1 + len(a.requests)
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodGet {
		a.requests = append(a.requests, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		a.keys = append(a.keys, r.Header.Get("Idempotency-Key"))
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/tunnels/prv_1":
		w.Header().Set("ETag", permanentETag(generation))
		answer(http.StatusOK, map[string]any{"data": a.lease()})
	case "PATCH /v1/tunnels/prv_1":
		lease := a.lease()
		var change map[string]string
		_ = json.Unmarshal(body, &change)
		lease["access_mode"] = change["access_mode"]
		w.Header().Set("ETag", permanentETag(generation+1))
		answer(http.StatusOK, map[string]any{"data": lease})
	case "POST /v1/tunnels/prv_1/make-permanent":
		switch {
		case r.Header.Get("If-Match") != permanentETag(generation):
			refuse("wrong_if_match")
		case a.conflicts > 0:
			a.conflicts--
			refuse("generation_conflict")
		case a.refusal != "":
			refuse(a.refusal)
		default:
			tunnel := validCommandTunnel()
			tunnel.Name = "web"
			answer(http.StatusOK, map[string]any{"data": api.TunnelMutation{Tunnel: tunnel, Changed: true}})
		}
	case "GET /v1/tunnels/tun_1":
		tunnel := validCommandTunnel()
		tunnel.Name = "web"
		w.Header().Set("ETag", tunnel.ETag)
		answer(http.StatusOK, map[string]any{"data": tunnel})
	default:
		answer(http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": r.Method + " " + r.URL.Path}})
	}
}

func (a *permanentAPI) client(t *testing.T) *api.Client {
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
}

func (a *permanentAPI) context(t *testing.T) context.Context {
	client := a.client(t)
	return withTunnelDependencies(t.Context(), func(d *tunnelDependencies) {
		d.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
		d.newKey = func() (string, error) { return "idem_1", nil }
	})
}

func runMakePermanent(t *testing.T, a *permanentAPI, args ...string) (string, error) {
	t.Helper()
	command := temporaryCommand()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(io.Discard)
	command.SetArgs(append([]string{"make-permanent"}, args...))
	err := command.ExecuteContext(a.context(t))
	return output.String(), err
}

func TestMakePermanentKeepsTheLinkAndNamesTheTunnel(t *testing.T) {
	server := &permanentAPI{conflicts: 1} // a renewal moved the lease in between: read again, same key
	output, err := runMakePermanent(t, server, "prv_1")
	if err != nil || !strings.Contains(output, "tunnel web") || !strings.Contains(output, validCommandTunnel().StableEndpoint) || !strings.Contains(output, "no time limit") {
		t.Fatalf("output %q, %v", output, err)
	}
	want := "POST /v1/tunnels/prv_1/make-permanent {}" // no name: the server takes the address's first label
	if !slices.Equal(server.requests, []string{want, want}) || !slices.Equal(server.keys, []string{"idem_1", "idem_1"}) {
		t.Fatalf("requests %q, keys %q", server.requests, server.keys)
	}
	server = &permanentAPI{}
	output, err = runMakePermanent(t, server, "prv_1", "--name", "web", "--json")
	var out api.TunnelMutation
	if err != nil || json.Unmarshal([]byte(output), &out) != nil || out.Tunnel.ID != "tun_1" || out.Tunnel.Name != "web" {
		t.Fatalf("json output %q, %v", output, err)
	}
	if !slices.Equal(server.requests, []string{`POST /v1/tunnels/prv_1/make-permanent {"name":"web"}`}) {
		t.Fatalf("requests %q", server.requests)
	}
}

func TestMakePermanentRefusalsArePlainSentences(t *testing.T) {
	for code, want := range map[string]string{
		"tunnel_name_conflict": "A tunnel with this name already exists. Choose another name.",
		"tunnel_ended":         "This tunnel has ended",
		"tunnel_not_permanent": "a shared file always ends",
		"tunnel_limit_reached": "plan limit for running tunnels is reached",
	} {
		_, err := runMakePermanent(t, &permanentAPI{refusal: code}, "prv_1")
		if message := commandFailureMessage(err, classifyCommandFailure(err)); err == nil || !strings.Contains(message, want) || strings.Contains(message, "server words") {
			t.Errorf("%s: %q, want %q", code, message, want)
		}
	}
	server := &permanentAPI{}
	for _, name := range []string{"bad name!", ""} {
		if _, err := runMakePermanent(t, server, "prv_1", "--name", name); err == nil || classifyCommandFailure(err).kind != commandUsage {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if len(server.requests) != 0 {
		t.Fatalf("a bad name reached the server: %q", server.requests)
	}
}

// The link menu and the Change form both make the temporary tunnel permanent in place, from any computer; nothing is stopped.
func TestScreensMakeATemporaryPermanentInPlace(t *testing.T) {
	const call = `POST /v1/tunnels/prv_1/make-permanent {"name":"web"}`
	for name, test := range map[string]struct {
		steps []menuStep
		want  []string
	}{
		"menu action":              {[]menuStep{{pick: "permanent"}}, []string{call}},
		"change form":              {[]menuStep{{pick: "change"}, {pick: "name"}, {pick: "submit"}}, []string{call}},
		"change form, team too":    {[]menuStep{{pick: "change"}, {cycle: []string{"access"}, pick: "name"}, {pick: "submit"}}, []string{`PATCH /v1/tunnels/prv_1 {"access_mode":"team"}`, call}},
		"change form, no lifetime": {[]menuStep{{pick: "change"}, {cycle: []string{"lifetime"}, pick: "name"}, {pick: "submit"}}, []string{call}},
	} {
		for _, here := range []bool{true, false} {
			if name == "change form, no lifetime" && !here {
				continue // another computer's temporary tunnel has no lifetime row
			}
			server := &permanentAPI{}
			script := &menuScript{t: t, steps: test.steps, answers: map[string]string{permanentNameTitle: "web"}}
			link := shareLink{temporary: true, id: "prv_1", url: "https://quiet-river-7.tunnel.example.test", target: "http://127.0.0.1:3000", access: "private", here: here}
			if err := linkMenu(script.command(server.context(t)), link); !errors.Is(err, selector.ErrCanceled) {
				t.Fatalf("%s: %v", name, err)
			}
			if !slices.Equal(server.requests, test.want) || len(script.runs) != 0 || len(script.shown) != 0 {
				t.Fatalf("%s here=%v: requests %q, ran %q, failures %q", name, here, server.requests, script.runs, script.shown)
			}
			last := script.menus[len(script.menus)-1]
			if last.Title != validCommandTunnel().StableEndpoint || !slices.Contains(itemIDs(last.Items), "pause") {
				t.Fatalf("%s: the screen is not the tunnel's: %q %q", name, last.Title, itemIDs(last.Items))
			}
		}
	}
	if got := permanentName("https://quiet-river-7.tunnel.example.test"); got != "quiet-river-7" {
		t.Fatalf("offered name %q", got)
	}
}

func TestSharedFileIsNotOfferedToBePermanent(t *testing.T) {
	link := shareLink{temporary: true, id: "prv_1", url: "https://quiet-river-7.tunnel.example.test", target: "file://item_1", access: "private", here: true}
	if slices.Contains(itemIDs(linkItems(link)), "permanent") {
		t.Fatal("the menu offers it")
	}
	script := &menuScript{t: t, steps: []menuStep{{pick: "change"}, {pick: "submit"}}}
	if err := linkMenu(script.command((&permanentAPI{target: "file"}).context(t)), link); !errors.Is(err, selector.ErrCanceled) {
		t.Fatal(err)
	}
	if ids := itemIDs(script.menus[1].Items); !slices.Equal(ids, []string{"submit", "access"}) {
		t.Fatalf("the form offers %q", ids)
	}
}

// watchingCarrier reports the temporary tunnel ready, then ends as `end` says once it has been made permanent elsewhere: after pb
// printed its link, since a temporary tunnel that ends before that was never started.
type watchingCarrier struct {
	reader  tunnellease.LeaseReader
	printed chan struct{}
	end     func(context.Context, tunnellease.LeaseReader, string) error
}

func (c *watchingCarrier) SetLeaseReader(reader tunnellease.LeaseReader) error {
	c.reader = reader
	return nil
}
func (*watchingCarrier) LeaseLifecycleOwnership() tunnellease.LeaseLifecycleOwnership {
	return tunnellease.LeaseLifecycleObserved
}
func (*watchingCarrier) Close(context.Context) error { return nil }
func (c *watchingCarrier) Run(ctx context.Context, lease tunnellease.Lease, ready func(tunnellease.Lease) error) error {
	lease.State, lease.AllocationState, lease.EdgeState, lease.OriginState = "ready", "ready", "ready", "ready"
	if err := ready(lease); err != nil {
		return err
	}
	select {
	case <-c.printed:
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.end(ctx, c.reader, lease.ID)
}

// ownedCarrier is served by this computer's service, as in production.
type ownedCarrier struct{ *watchingCarrier }

func (ownedCarrier) NeedsOwnerSessionLease() bool { return true }

func newOwnerLeases(t *testing.T) http.Handler {
	t.Helper()
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: make(chan struct{})})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry, TTL: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(); _ = registry.Close() })
	return manager
}

// A foreground `pb preview` whose temporary tunnel became a lasting one ends with exit 0 and says so, whichever part of it notices
// first; any other end stays the failure it was.
func TestForegroundTemporaryMadePermanentEndsCleanly(t *testing.T) {
	watched := func(ctx context.Context, reader tunnellease.LeaseReader, id string) error {
		_, err := reader.Get(ctx, id)
		return err
	}
	lost := func(context.Context, tunnellease.LeaseReader, string) error {
		return tunnellease.ErrLeaseObserverTerminal
	}
	untilCtrlC := func(ctx context.Context, _ tunnellease.LeaseReader, _ string) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for name, test := range map[string]struct {
		end       func(context.Context, tunnellease.LeaseReader, string) error
		permanent bool
		json      bool
		stopped   bool // by the user: no failure
	}{
		"the watch sees the tunnel": {watched, true, false, false},
		"the session ended first":   {lost, true, false, false},
		"json":                      {watched, true, true, false},
		"really lost":               {lost, false, false, false},
		"Ctrl+C before the watch":   {untilCtrlC, true, false, true},
		"Ctrl+C":                    {untilCtrlC, false, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			server := &permanentAPI{permanent: test.permanent}
			owner := ""
			created := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnels" {
					server.ServeHTTP(w, r)
					return
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				owner, _ = requestLease(body)["owner_session_id"].(string)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("ETag", permanentETag(1))
				w.Header().Set("X-Paperboat-Operation-ID", "operation_tunnel_cli_1")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": temporaryCommandLease("prv_1", "machine_cli", owner, "local_lease", "http", "127.0.0.1:3000", "connecting")})
			}))
			defer created.Close()
			client := api.New(created.URL, config.Credential{AccessToken: "token"}, created.Client())
			printed := make(chan struct{})
			firstPrint := sync.OnceFunc(func() { close(printed) })
			deps := defaultTunnelDependencies()
			deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
			deps.machineID = func() (string, error) { return "machine_cli", nil }
			deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
				return ownedCarrier{&watchingCarrier{end: test.end, printed: printed}}, nil
			}
			owners := &recordingOwnerLeaseHandler{next: newOwnerLeases(t)}
			ownerServer := httptest.NewServer(owners)
			defer ownerServer.Close()
			ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", ownerServer.Client())
			if err != nil {
				t.Fatal(err)
			}
			deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			command := temporaryCommand()
			var output, errors bytes.Buffer
			command.SetOut(io.MultiWriter(&output, writerFunc(func(p []byte) (int, error) {
				if test.stopped {
					cancel() // Ctrl+C
				} else {
					firstPrint()
				}
				return len(p), nil
			})))
			command.SetErr(&errors)
			args := []string{"3000"}
			if test.json {
				args = append(args, "--json")
			}
			command.SetArgs(args)
			err = command.ExecuteContext(context.WithValue(ctx, tunnelDependenciesKey{}, deps))
			// Handed to this computer's service, which serves on until the tunnel does, instead of ended here.
			if handed := owners.count(http.MethodPatch) == 1; handed != test.permanent {
				t.Fatalf("owner lease calls %v", owners.methods())
			}
			said := "the link stays up as tunnel web."
			switch {
			case !test.permanent:
				if (err == nil) != test.stopped || strings.Contains(output.String(), said) {
					t.Fatalf("a lost temporary tunnel ended as %v: %q", err, output.String())
				}
			case err != nil:
				t.Fatal(err)
			case test.json:
				var lease api.TunnelLease
				if json.Unmarshal(output.Bytes(), &lease) != nil || !strings.Contains(errors.String(), said) {
					t.Fatalf("stdout %q, stderr %q", output.String(), errors.String())
				}
			case !strings.Contains(output.String(), said):
				t.Fatalf("output %q", output.String())
			}
		})
	}
}

func TestLiveViewEndsWhenItsTemporaryBecameATunnel(t *testing.T) {
	model := temporaryConsoleModel{ctx: t.Context(), lease: tunnellease.Lease{State: "ready"}, input: textinput.New()}
	next, command := model.Update(temporaryConsoleStatus{lease: api.TunnelLease{State: "ready", Permanent: true}})
	if ended := next.(temporaryConsoleModel); command == nil || !ended.stopped || !errors.Is(ended.outcome.err, errTunnelMadePermanent) {
		t.Fatalf("the view stayed open: %+v", ended.outcome)
	}
}

func walkCommands(command *cobra.Command, visit func(*cobra.Command)) {
	visit(command)
	for _, child := range command.Commands() {
		walkCommands(child, visit)
	}
}

// One setting has one name: a link's lifetime is --ttl, and a temporary link is `pb preview`.
func TestNoCommandHasEphemeralOrDuration(t *testing.T) {
	root := newRootCommand()
	walkCommands(root, func(command *cobra.Command) {
		for _, name := range []string{"ephemeral", "duration"} {
			if command.Flags().Lookup(name) != nil || command.PersistentFlags().Lookup(name) != nil {
				t.Errorf("%s has --%s", command.CommandPath(), name)
			}
		}
		for _, text := range []string{command.Long, command.Example, command.Use} {
			if strings.Contains(text, "--ephemeral") || strings.Contains(text, "--duration") || strings.Contains(text, "pb tunnel stop") {
				t.Errorf("%s still mentions a removed name", command.CommandPath())
			}
		}
	})
	if command, _, err := root.Find([]string{"tunnel", "stop"}); err == nil && command.Name() == "stop" {
		t.Fatal("pb tunnel stop exists")
	}
}

// pb preview and pb tunnel create list the settings both have first, in one order and with one sentence each.
func TestTemporaryAndTunnelShareTheirSettings(t *testing.T) {
	shared := []string{"public", "private", "team", "allow", "ttl", "domain", "host-header"}
	usage := func(command *cobra.Command) (names, texts []string) {
		command.Flags().VisitAll(func(flag *pflag.Flag) {
			if !flag.Hidden {
				names, texts = append(names, flag.Name), append(texts, flag.Usage)
			}
		})
		return names, texts
	}
	temporaryNames, temporaryTexts := usage(temporaryCommand())
	tunnelNames, tunnelTexts := usage(tunnelCreateCommand())
	n := len(shared)
	if !slices.Equal(temporaryNames[:n], shared) || !slices.Equal(tunnelNames[:n], shared) || !slices.Equal(temporaryTexts[:n], tunnelTexts[:n]) {
		t.Fatalf("temporary tunnel %q\ntunnel %q", temporaryNames, tunnelNames)
	}
}

func TestTunnelCreateSendsTheHostHeader(t *testing.T) {
	var input api.TunnelCreateInput
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&input)
		}
		tunnel := validCommandTunnel()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelMutation{Tunnel: tunnel, Changed: true}})
	})
	if out, _, err := executeAdversarialTunnelCommand(t, deps, "create", "demo", "3000", "--host-header", "https://App.example.test/"); err != nil {
		t.Fatalf("%q, %v", out, err)
	}
	if input.Origin.HostOverride == nil || *input.Origin.HostOverride != "app.example.test" || input.Origin.PreserveHost == nil || *input.Origin.PreserveHost {
		t.Fatalf("origin = %+v", input.Origin)
	}
	first, _ := tunnelCreateRequestDigest("demo", "", "http", "127.0.0.1:3000", "", "", "", 0, nil, nil, "")
	second, _ := tunnelCreateRequestDigest("demo", "", "http", "127.0.0.1:3000", "", "", "app.example.test", 0, nil, nil, "")
	if first == second {
		t.Fatal("a create with another Host resumes the first one")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
