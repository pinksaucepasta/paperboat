package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

func TestTemporaryConsoleTransferPreservesURLAndCleansCanceledHandoff(t *testing.T) {
	for _, mode := range []string{"success", "cancel", "retry", "uncertain"} {
		t.Run(mode, func(t *testing.T) {
			cancelAfterTransfer := mode == "cancel" || mode == "uncertain"
			registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: make(chan struct{})})
			if err != nil {
				t.Fatal(err)
			}
			defer registry.Close()
			manager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry})
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			patchCalls := 0
			ownerHandler := &recordingOwnerLeaseHandler{next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					patchCalls++
					if mode == "retry" && patchCalls == 1 {
						w.WriteHeader(http.StatusConflict)
						return
					}
					if mode == "uncertain" {
						manager.ServeHTTP(httptest.NewRecorder(), r)
						w.WriteHeader(http.StatusBadGateway)
						return
					}
				}
				manager.ServeHTTP(w, r)
			})}
			ownerServer := httptest.NewServer(ownerHandler)
			defer ownerServer.Close()
			ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", ownerServer.Client())
			if err != nil {
				t.Fatal(err)
			}
			var ownerDone <-chan struct{}
			apiServer := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
				if r.Method == http.MethodGet { // was it made permanent?
					return nil, "", http.StatusNotFound
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnels" {
					t.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
					return nil, "", 500
				}
				owner := requestLease(body)["owner_session_id"].(string)
				ownerDone, err = registry.OwnerSessionDoneForTarget("account_cli", "machine_cli", owner, tunnellease.OwnerSessionLocalLease, tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"})
				if err != nil {
					t.Error(err)
				}
				return temporaryCommandLease("prv_background_1", "machine_cli", owner, "local_lease", "http", "127.0.0.1:3000", "connecting"), `"ptv1:tunnel:cHJ2X2JhY2tncm91bmRfMQ:1"`, http.StatusOK
			})
			defer apiServer.Close()
			client := api.New(apiServer.URL, config.Credential{AccessToken: "test-token"}, apiServer.Client())
			carrier := &backgroundOwnerLeaseCarrier{productionOwnerLeaseCarrier: productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1)}}
			deps := defaultTunnelDependencies()
			deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
			deps.machineID = func() (string, error) { return "machine_cli", nil }
			deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
				return carrier, nil
			}
			deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
			deps.isTerminal = func(*cobra.Command) bool { return true }
			deps.console = func(command *cobra.Command, lease tunnellease.Lease, target tunnellease.LeaseTarget, visibility string, domains []string, client *api.Client, ended <-chan error, transfer func(context.Context, time.Duration) (time.Time, error)) (temporaryConsoleResult, error) {
				if lease.State != "ready" || lease.Endpoint == "" {
					t.Fatal("console started before readiness")
				}
				deadline, err := transfer(command.Context(), 30*time.Minute)
				if mode == "retry" {
					if err == nil {
						t.Fatal("failed transfer was confirmed")
					}
					select {
					case <-ownerDone:
						t.Fatal("failed transfer ended foreground")
					default:
					}
					deadline, err = transfer(command.Context(), 30*time.Minute)
				}
				if err != nil {
					return temporaryConsoleResult{}, err
				}
				if time.Until(deadline) < 29*time.Minute {
					t.Fatal("unexpected transfer deadline")
				}
				select {
				case <-ownerDone:
					t.Fatal("handoff closed dispatch")
				default:
				}
				if cancelAfterTransfer {
					return temporaryConsoleResult{}, nil
				}
				return temporaryConsoleResult{action: "background", output: lease.Endpoint}, nil
			}
			command := temporaryCommand()
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"3000"})
			runErr := command.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps))
			if mode == "uncertain" {
				if runErr == nil {
					t.Fatal("uncertain handoff not reported")
				}
			} else if runErr != nil {
				t.Fatal(runErr)
			}
			wantPatch := 1
			if mode == "retry" {
				wantPatch = 2
			}
			if ownerHandler.count(http.MethodPost) != 1 || ownerHandler.count(http.MethodPatch) != wantPatch {
				t.Fatalf("unexpected owner calls: %v", ownerHandler.methods())
			}
			if cancelAfterTransfer {
				if ownerHandler.count(http.MethodDelete) != 1 {
					t.Fatal("canceled handoff left owner behind")
				}
				select {
				case <-ownerDone:
				default:
					t.Fatal("canceled handoff left dispatch running")
				}
			} else {
				if ownerHandler.count(http.MethodDelete) != 0 {
					t.Fatal("successful transfer released owner")
				}
				select {
				case <-ownerDone:
					t.Fatal("successful transfer stopped forwarding")
				default:
				}
			}
		})
	}
}

func TestTemporaryConsoleControlsAndErrors(t *testing.T) {
	model := temporaryConsoleModel{ctx: context.Background(), lease: tunnellease.Lease{Endpoint: "https://tunnel.example", State: "ready"}, target: tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, visibility: "private", input: textinput.New(), perform: func(action, value string) tea.Cmd {
		return func() tea.Msg { return temporaryConsoleResult{action: action} }
	}}
	next, _ := model.Update(tea.KeyPressMsg{Text: string('b')})
	background := next.(temporaryConsoleModel)
	if background.prompt != "background" || background.input.Value() != "30m" {
		t.Fatal("background duration prompt missing")
	}
	next, _ = model.Update(tea.KeyPressMsg{Text: string('t')})
	tunnel := next.(temporaryConsoleModel)
	if tunnel.prompt != "tunnel" || tunnel.input.Value() != "tunnel" || !strings.Contains(tunnel.View().Content, "Keeps this link") {
		t.Fatal("making it permanent did not offer the address's name or say the link stays")
	}
	model.domains = []string{"app.example.com"} // custom domains stay with the link
	next, _ = model.Update(tea.KeyPressMsg{Text: string('t')})
	if next.(temporaryConsoleModel).prompt != "tunnel" {
		t.Fatal("a temporary tunnel with custom domains was not offered to be made permanent")
	}
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { faults = append(faults, fault) })
	defer restore()
	privateCause := errors.New("connector unavailable private-token=do-not-display")
	next, cmd := model.Update(temporaryConsoleResult{action: "tunnel", err: privateCause})
	updated := next.(temporaryConsoleModel)
	if cmd != nil || updated.stopped || !strings.Contains(updated.status, "Paperboat could not finish the command.") || strings.Contains(updated.View().Content, privateCause.Error()) {
		t.Fatal("failure terminated live temporary tunnel")
	}
	if len(faults) != 1 || faults[0].Component != "paperboat-cli" || faults[0].Operation != "preview" || faults[0].Stage != "command" || faults[0].Code != "command_failed" {
		t.Fatalf("consumed action failure was not observed once at its owner: %+v", faults)
	}
	if strings.Contains(strings.Join(faults[0].ErrorChain, " "), "private-token") {
		t.Fatalf("fault included private cause text: %+v", faults[0])
	}
	model.busy = true
	_, cmd = model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("busy action disabled cancellation")
	}
}

func TestTemporaryConsolePollFailureObservationRecoversAndAvoidsOwnedHTTPDuplicate(t *testing.T) {
	const reference = "support_7f1460c8-4207-4e11-a82c-a7c0c0a6f8cb"
	ctx := supportref.WithContext(context.Background(), reference)
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { faults = append(faults, fault) })
	defer restore()
	model := temporaryConsoleModel{ctx: ctx, lease: tunnellease.Lease{Endpoint: "https://tunnel.example", State: "ready"}, input: textinput.New()}
	privateCause := errors.New("poll body included private-credential=do-not-display")

	apply := func(input tea.Msg) temporaryConsoleModel {
		t.Helper()
		next, _ := model.Update(input)
		model = next.(temporaryConsoleModel)
		return model
	}
	first := apply(temporaryConsoleStatus{err: privateCause})
	if len(faults) != 1 || faults[0].Stage != "control_request" || faults[0].Code != "control_request_failed" || faults[0].SupportReference != reference {
		t.Fatalf("poll failure was not correlated to one safe observation: %+v", faults)
	}
	if !strings.Contains(first.pollError, "Support reference: "+reference) || strings.Contains(first.pollError, privateCause.Error()) || strings.Contains(strings.Join(faults[0].ErrorChain, " "), "private-credential") {
		t.Fatalf("poll failure presentation or fault leaked its cause: status=%q fault=%+v", first.pollError, faults[0])
	}
	apply(temporaryConsoleStatus{err: privateCause})
	if len(faults) != 1 {
		t.Fatalf("unchanged poll failure produced duplicate observations: %d", len(faults))
	}
	apply(temporaryConsoleStatus{lease: api.TunnelLease{State: "ready"}})
	if model.pollError != "" || model.lastPollFault != nil || model.pollObserved {
		t.Fatal("healthy poll did not clear the failure episode")
	}
	apply(temporaryConsoleStatus{err: privateCause})
	if len(faults) != 2 {
		t.Fatalf("poll failure after recovery was not observed as a new episode: %d", len(faults))
	}

	apply(temporaryConsoleStatus{err: context.Canceled})
	if len(faults) != 2 {
		t.Fatalf("pure cancellation was observed as a failed poll: %d", len(faults))
	}
	apply(temporaryConsoleStatus{err: errors.Join(context.Canceled, syscall.EIO)})
	if len(faults) != 3 || faults[2].Code != "control_request_failed" {
		t.Fatalf("mixed cancellation and operational failure was hidden: %+v", faults)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"service_unavailable","message":"private server detail"}}`)
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{}, server.Client())
	prior := len(faults)
	_, requestErr := client.GetTunnelLease(ctx, "tunnel_temporary")
	if requestErr == nil || !errorreport.HTTPAttemptObserved(requestErr) {
		t.Fatalf("fixture did not produce an already observed HTTP attempt: %v", requestErr)
	}
	if len(faults) != prior+1 {
		t.Fatalf("HTTP transport did not own exactly one attempt observation: before=%d after=%d", prior, len(faults))
	}
	apply(temporaryConsoleStatus{err: requestErr})
	if len(faults) != prior+1 {
		t.Fatalf("console duplicated an HTTP-owned attempt: before=%d after=%d", prior, len(faults))
	}
	if faults[len(faults)-1].HTTPStatus != http.StatusServiceUnavailable || faults[len(faults)-1].SupportReference != reference || strings.Contains(strings.Join(faults[len(faults)-1].ErrorChain, " "), "private server detail") {
		t.Fatalf("HTTP attempt lost its safe status or reference: %+v", faults[len(faults)-1])
	}
}

func TestTemporaryConsoleResizesSanitizesAndPreservesActionErrors(t *testing.T) {
	model := temporaryConsoleModel{lease: tunnellease.Lease{Endpoint: "https://tunnel.example/\x1b]52;c;payload\x07", State: "ready"}, target: tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, visibility: "private", input: textinput.New(), status: "Try the connector again"}
	next, _ := model.Update(tea.WindowSizeMsg{Width: 28, Height: 12})
	model = next.(temporaryConsoleModel)
	next, _ = model.Update(temporaryConsoleStatus{lease: api.TunnelLease{State: "ready", Domains: []api.TunnelDomain{{Hostname: "app.example.com", State: "waiting_dns", Certificate: tunnelv1.DomainCertificate{State: "pending"}}}}})
	model = next.(temporaryConsoleModel)
	if model.status != "Try the connector again" || !strings.Contains(model.content(), "waiting_dns") {
		t.Fatal("poll lost domain status or action error")
	}
	// v2 styles always emit SGR; the injected payload may not add other controls.
	view := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(model.View().Content, "")
	if strings.Contains(view, "payload") || strings.Contains(view, "\x1b") {
		t.Fatal("terminal control sequence was rendered")
	}
	for _, line := range strings.Split(view, "\n") {
		if ansi.StringWidth(line) > 28 {
			t.Fatalf("line exceeds terminal: %q", line)
		}
	}
	if len(strings.Split(view, "\n")) > 12 {
		t.Fatal("view exceeds terminal height")
	}
	next, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	scrolledView := next.(temporaryConsoleModel).view
	if scrolledView.YOffset() == 0 {
		t.Fatal("long domain content cannot be scrolled")
	}
	scrolled := next.(temporaryConsoleModel).View().Content
	for _, required := range []string{"Status", "Try the connector again", "s stop", "Esc/Ctrl+C"} {
		if !strings.Contains(scrolled, required) {
			t.Fatalf("scroll hid mandatory content %q: %s", required, scrolled)
		}
	}
}

func TestTemporaryConsolePreferencesPanelsKeysAndSafetyControls(t *testing.T) {
	doc := preferences.Default()
	doc.TUI.Keys = map[string]string{"tunnel_open": "x", "tunnel_background": "y", "tunnel_permanent": "z", "tunnel_stop": "w"}
	doc.TUI.TunnelPanels = []string{"expiry", "target"}
	model := temporaryConsoleModel{ctx: preferences.WithContext(context.Background(), doc), lease: tunnellease.Lease{Endpoint: "https://tunnel.example", State: "ready"}, target: tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, visibility: "private", domains: []string{"app.example.com"}, input: textinput.New(), status: "Action needs retry", perform: func(action, value string) tea.Cmd {
		return func() tea.Msg { return temporaryConsoleResult{action: action} }
	}}
	content := model.content()
	if strings.Contains(content, "Visibility") || strings.Contains(content, "Domains") || strings.Index(content, "How long") > strings.Index(content, "Target") {
		t.Fatalf("panels not applied: %s", content)
	}
	for _, required := range []string{"https://tunnel.example", "Status", "Action needs retry", "x open browser", "y keep in background", "z make permanent", "w stop"} {
		if !strings.Contains(content, required) {
			t.Fatalf("missing mandatory content %q", required)
		}
	}
	next, cmd := model.Update(tea.KeyPressMsg{Text: string('x')})
	if cmd == nil || cmd().(temporaryConsoleResult).action != "open" || !next.(temporaryConsoleModel).busy {
		t.Fatal("configured open binding was not dispatched")
	}
	next, _ = model.Update(tea.KeyPressMsg{Text: string('y')})
	if next.(temporaryConsoleModel).prompt != "background" {
		t.Fatal("configured background binding was not dispatched")
	}
	next, _ = model.Update(tea.KeyPressMsg{Text: string('b')})
	if next.(temporaryConsoleModel).prompt != "" {
		t.Fatal("old binding remains active after override")
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: 'c', Mod: tea.ModCtrl}} {
		busy := model
		busy.busy = true
		_, cmd := busy.Update(key)
		if cmd == nil {
			t.Fatal("busy action removed safety control")
		}
	}
	doc.TUI.TunnelPanels = []string{}
	model.ctx = preferences.WithContext(context.Background(), doc)
	content = model.content()
	if strings.Contains(content, "Target") || strings.Contains(content, "How long") || !strings.Contains(content, "Status") {
		t.Fatal("explicit empty panels did not preserve only mandatory content")
	}
	doc.TUI.TunnelPanels = nil
	doc.TUI.Density = "compact"
	model.ctx = preferences.WithContext(context.Background(), doc)
	compact := model.content()
	if !strings.Contains(compact, "Who can open it") || strings.Contains(compact, "\n\n") {
		t.Fatal("default panels or compact density not applied")
	}
}

func TestTemporaryConsoleThemeAndAccentAreContextLocal(t *testing.T) {
	doc := preferences.Default()
	doc.TUI.Theme = "dark"
	doc.TUI.Accent = "#123456"
	model := temporaryConsoleModel{ctx: preferences.WithContext(context.Background(), doc), lease: tunnellease.Lease{Endpoint: "https://tunnel.example", State: "ready"}, width: 80, height: 24, input: textinput.New()}
	colored := model.View().Content
	if !strings.Contains(colored, "38;2;18;52;86") {
		t.Fatalf("context accent not applied: %q", colored)
	}
	doc.TUI.Theme = "mono"
	mono := model
	mono.ctx = preferences.WithContext(context.Background(), doc)
	if strings.Contains(mono.View().Content, "38;") || strings.Contains(mono.View().Content, "48;") {
		t.Fatal("mono theme emitted foreground/background colors")
	}
	if model.View().Content != colored {
		t.Fatal("another console theme changed the original instance")
	}
}

// Mouse moves, scrolling and poll ticks arrive constantly; none of them may re-wrap the
// body, and View must draw the viewport as it is instead of laying it out again.
func TestTemporaryConsoleLaysOutOnlyWhenContentChanges(t *testing.T) {
	model := temporaryConsoleModel{ctx: context.Background(), lease: tunnellease.Lease{Endpoint: "https://tunnel.example", State: "ready"}, target: tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, visibility: "private", input: textinput.New()}
	next, _ := model.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	model = next.(temporaryConsoleModel)
	if !strings.Contains(model.view.View(), "127.0.0.1:3000") {
		t.Fatalf("resize did not lay the body out: %q", model.view.View())
	}
	model.view.SetContent("SENTINEL")
	if !strings.Contains(model.View().Content, "SENTINEL") {
		t.Fatal("View re-laid-out the viewport")
	}
	for _, msg := range []tea.Msg{tea.MouseMotionMsg{X: 3, Y: 3}, tea.MouseWheelMsg{Button: tea.MouseWheelDown}, temporaryConsoleTick{}, tea.KeyPressMsg{Code: tea.KeyDown}} {
		next, _ = model.Update(msg)
		if !strings.Contains(next.(temporaryConsoleModel).view.View(), "SENTINEL") {
			t.Fatalf("%T re-laid-out the unchanged body", msg)
		}
	}
	next, _ = model.Update(temporaryConsoleStatus{lease: api.TunnelLease{State: "ready"}})
	if strings.Contains(next.(temporaryConsoleModel).view.View(), "SENTINEL") {
		t.Fatal("a status poll left stale content")
	}
	next, _ = model.Update(tea.KeyPressMsg{Text: "b"})
	if got := next.(temporaryConsoleModel); got.prompt != "background" || strings.Contains(got.view.View(), "SENTINEL") {
		t.Fatalf("opening a prompt did not re-lay-out the shorter viewport (prompt %q)", got.prompt)
	}
}
