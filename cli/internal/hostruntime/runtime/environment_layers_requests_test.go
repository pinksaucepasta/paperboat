//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents/eventstest"
)

// layerControlPlane is a control plane holding one Personal variable, VALUE, for a machine it has given the key.
type layerControlPlane struct {
	service *layerEnvironmentService
	launch  context.Context

	mu        sync.Mutex
	delivery  api.VaultLayerDelivery
	record    api.VaultRecordState
	withdrawn bool
	silent    bool   // no answer to a lookup
	hold      func() // runs between reading what a lookup is answered with and sending it
	requests  []string
	report    func() int // answers an observation report with a status; nil accepts it
	set       func(value string)
}

func newLayerControlPlane(t *testing.T) *layerControlPlane {
	t.Helper()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	registration := layerRegistration(t)
	registration.AccountID = "account_1"
	root := filepath.Join(t.TempDir(), "runtime")
	source, err := productionEnvironmentKeySourceForState(root, registration)
	if err != nil {
		t.Fatal(err)
	}
	material, err := source.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(material.Destroy)
	public, err := material.Public()
	if err != nil {
		t.Fatal(err)
	}
	// The report has its own identity, as in production: it is signed while the next launch signs its lookup.
	credentials := &layerTestCredentials{token: "helper-token", proof: []byte("helper-proof")}
	observations := &layerTestCredentials{token: "machine-control-token", proof: []byte("machine-control-proof")}
	plane := &layerControlPlane{launch: envinject.WithLaunchContext(t.Context(), "personal", "account_1")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		if name == "key" {
			writeLayerRecipientRegistrationResponse(t, w, r, credentials, registration, material.Generation, public[:])
			return
		}
		plane.mu.Lock()
		plane.requests = append(plane.requests, name)
		delivery, record, withdrawn, silent, report, hold := plane.delivery, plane.record, plane.withdrawn, plane.silent, plane.report, plane.hold
		plane.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		switch name {
		case "layers":
			if hold != nil {
				hold()
			}
			if silent {
				panic(http.ErrAbortHandler)
			}
			if withdrawn {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"forbidden"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.VaultLayerContext{WorkspaceID: "personal", ActorAccountID: "account_1", MachineID: "machine_1", Recipient: delivery.Recipient, Layers: []api.VaultLayerDelivery{delivery}}})
		case "records":
			after, _ := strconv.ParseUint(r.URL.Query().Get("after_sequence"), 10, 64)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.VaultRecordsPage{Records: []api.VaultRecordState{record}, Sequence: record.Sequence, AfterSequence: after}})
		case "layer-observations":
			if report != nil {
				if status := report(); status != http.StatusOK {
					w.WriteHeader(status)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"operation_id": r.Header.Get("Idempotency-Key"), "accepted": true}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	writer, key := bytes.Repeat([]byte{0x49}, 32), bytes.Repeat([]byte{7}, 32)
	sourceID := env.DocumentID([32]byte{1})
	layer, err := env.SealVaultScopeKey(t.Context(), env.VaultLayerClaims{Issuer: server.URL, RecipientAccount: "account_1", MachineID: "machine_1", InstallationGeneration: uint64(registration.InstallationGeneration), HostKeyGeneration: material.Generation, HostPublic: public[:], DeliveryGeneration: 1, Previous: make([]byte, 32), FenceGeneration: 1, Source: env.VaultLayerSource{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: "account_1", KeyEpoch: 1, Revision: 1, Digest: sourceID[:]}, WriterAccount: "account_1", WriterVaultGeneration: 1}, writer, key)
	if err != nil {
		t.Fatal(err)
	}
	writerPublic := base64.RawURLEncoding.EncodeToString(layer.Claims.WriterPublic)
	plane.delivery = api.VaultLayerDelivery{Recipient: api.VaultLayerRecipient{RecipientAccount: "account_1", MachineID: "machine_1", InstallationGeneration: uint64(registration.InstallationGeneration), HostKeyGeneration: material.Generation, HostPublic: base64.RawURLEncoding.EncodeToString(public[:]), DeliveryGeneration: 1, DocumentID: layer.ID.String(), FenceGeneration: 1}, Source: api.VaultLayerSource{VaultLayerCoordinate: api.VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: "account_1"}, KeyEpoch: 1, Revision: 1, DocumentID: sourceID.String()}, WriterAccount: "account_1", WriterPublic: writerPublic, Envelope: base64.RawURLEncoding.EncodeToString(layer.Raw), State: "ready"}
	plane.set = func(value string) {
		t.Helper()
		plane.mu.Lock()
		defer plane.mu.Unlock()
		revision := plane.record.Revision + 1
		record, err := env.SealVaultRecord(context.Background(), env.VaultRecordClaims{Issuer: server.URL, WorkspaceID: "personal", OwnerKind: "personal", OwnerID: "account_1", KeyEpoch: 1, Revision: revision, WriterAccount: "account_1", WriterVaultGeneration: 1}, key, writer, "VALUE", []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		plane.record = api.VaultRecordState{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: "account_1", KeyEpoch: 1, RecordID: record.Claims.RecordID, Revision: revision, Sequence: revision, DocumentID: record.ID.String(), WriterPublic: writerPublic, Envelope: base64.RawURLEncoding.EncodeToString(record.Raw)}
		plane.delivery.RecordSequence = revision
	}
	plane.set("one")
	plane.service = newLayerEnvironmentService(root, layerServiceURL(t, server.URL), server.Client().Transport, registration, credentials, observations)
	if err := plane.service.registerLayerRecipient(t.Context()); err != nil {
		t.Fatal(err)
	}
	return plane
}

func (p *layerControlPlane) start(t *testing.T) {
	t.Helper()
	if err := p.service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := p.service.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
}

func (p *layerControlPlane) saved(t *testing.T) int {
	t.Helper()
	pending, err := p.service.layers.PendingObservations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(pending)
}

func (p *layerControlPlane) launched() string {
	values, err := p.service.EnvironmentForLaunch(p.launch)
	return fmt.Sprint(values, err)
}

func (p *layerControlPlane) asked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

// The first `pb env run`, exec or terminal after a delivery made three requests in a row. The third only tells
// Paperboat that the layer was applied, and nobody starting a command waits for that.
func TestLaunchDoesNotWaitForItsLayerReport(t *testing.T) {
	plane := newLayerControlPlane(t)
	reached, answer := make(chan struct{}, 8), make(chan int)
	plane.report = func() int { reached <- struct{}{}; return <-answer }
	plane.start(t)
	launched := make(chan error, 1)
	go func() {
		values, err := plane.service.EnvironmentForLaunch(plane.launch)
		if err == nil && !slices.Equal(values, []string{"VALUE=one"}) {
			t.Errorf("launch got %d values, want the one set", len(values))
		}
		launched <- err
	}()
	select {
	case err := <-launched:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second): // the report itself gives up after 5 s
		t.Fatal("the launch waited for its report to be answered")
	}
	<-reached
	if plane.saved(t) != 1 {
		t.Fatal("a report on its way is no longer saved")
	}
	// Nor does the next launch wait for a report still on its way.
	next, cancel := context.WithTimeout(plane.launch, 4*time.Second)
	defer cancel()
	if _, err := plane.service.EnvironmentForLaunch(next); err != nil {
		t.Fatal(err)
	}
	answer <- http.StatusServiceUnavailable
	<-reached // the second launch's own attempt repeats the refused report
	if plane.saved(t) != 1 {
		t.Fatal("a refused report was dropped")
	}
	answer <- http.StatusOK
	for deadline := time.Now().Add(5 * time.Second); plane.saved(t) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("an accepted report stayed saved")
		}
	}
	if asked := plane.asked(); !slices.Equal(asked, []string{"layers", "records", "layer-observations", "layers", "layer-observations"}) {
		t.Fatalf("requests=%q", asked)
	}
}

// Stopping the service neither hangs on a report nor loses it.
func TestShutdownKeepsAReportThatWasNotAnswered(t *testing.T) {
	plane := newLayerControlPlane(t)
	reached, answer := make(chan struct{}, 1), make(chan int)
	defer close(answer)
	plane.report = func() int { reached <- struct{}{}; return <-answer }
	if err := plane.service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := plane.service.EnvironmentForLaunch(plane.launch); err != nil {
		t.Fatal(err)
	}
	<-reached
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := plane.service.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if plane.saved(t) != 1 {
		t.Fatal("an unanswered report was dropped at shutdown")
	}
}

// Pairing asks once and its process then ends, so its report is sent before it returns.
func TestAServiceThatWasNotStartedReportsBeforeItReturns(t *testing.T) {
	plane := newLayerControlPlane(t)
	if _, err := plane.service.EnvironmentForLaunch(plane.launch); err != nil {
		t.Fatal(err)
	}
	if plane.saved(t) != 0 || !slices.Equal(plane.asked(), []string{"layers", "records", "layer-observations"}) {
		t.Fatalf("saved=%d requests=%q", plane.saved(t), plane.asked())
	}
}

// Paperboat tells no machine that ENV changed (no machine-events topic moves for it), so a start asks before it uses
// what the machine holds: a value set just before is used, and a withdrawn grant gives nothing, at the very next start.
func TestEveryStartSeesTheLastChangeAndAWithdrawnGrant(t *testing.T) {
	plane := newLayerControlPlane(t)
	plane.start(t)
	for _, value := range []string{"one", "two", "three"} {
		if value != "one" {
			plane.set(value)
		}
		values, err := plane.service.EnvironmentForLaunch(plane.launch)
		if err != nil || !slices.Equal(values, []string{"VALUE=" + value}) {
			t.Fatalf("the start after setting %q got %q, %v", value, values, err)
		}
	}
	plane.mu.Lock()
	plane.withdrawn = true
	plane.mu.Unlock()
	for range 2 {
		if values, err := plane.service.EnvironmentForLaunch(plane.launch); err == nil || len(values) != 0 {
			t.Fatalf("a start after the grant was withdrawn got %d values, %v", len(values), err)
		}
	}
}

// pb env run took the shell hook's copy, up to a minute old: a program started right after `pb env set` got the old
// value, or one that was withdrawn. It asks at every start, and only shell startup keeps the copy.
func TestEnvRunSeesAValueSetJustBefore(t *testing.T) {
	plane := newLayerControlPlane(t)
	plane.start(t)
	handler := newShellEnvironmentHandler(plane.service, "secret")
	ask := func(path string) string {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"workspace_id":"personal","account_id":"account_1"}`))
		request.Header.Set("Authorization", "Bearer secret")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Body.String()
	}
	if got := ask(ShellEnvironmentPath) + ask(ShellEnvironmentLaunchPath); strings.Count(got, "VALUE=one") != 2 {
		t.Fatalf("first values = %s", got)
	}
	plane.set("two")
	if got := ask(ShellEnvironmentLaunchPath); !strings.Contains(got, "VALUE=two") || !strings.Contains(got, `"held":false`) {
		t.Fatalf("the run after the set got %s", got)
	}
	if got := ask(ShellEnvironmentPath); !strings.Contains(got, "VALUE=one") {
		t.Fatalf("a new shell did not use its copy: %s", got)
	}
	plane.mu.Lock()
	plane.silent = true
	plane.mu.Unlock()
	if got := ask(ShellEnvironmentLaunchPath); !strings.Contains(got, "VALUE=two") || !strings.Contains(got, `"held":true`) {
		t.Fatalf("the run without an answer got %s", got)
	}
	plane.mu.Lock()
	plane.silent, plane.withdrawn = false, true
	plane.mu.Unlock()
	if got := ask(ShellEnvironmentLaunchPath); strings.Contains(got, "VALUE=") {
		t.Fatalf("a withdrawn value was given: %s", got)
	}
}

// A start took the answer of a lookup another start had sent before `pb env set`, or gave up waiting behind it and took
// the copy from before, so it ran with the old value although the set had returned. The lookup of its own is sent when
// the running one ends, its wait counts from there, and starts that wait together share it.
func TestAStartNeverUsesALookupSentBeforeIt(t *testing.T) {
	plane := newLayerControlPlane(t)
	plane.start(t)
	if _, err := plane.service.EnvironmentForLaunch(plane.launch); err != nil { // the machine holds the first value
		t.Fatal(err)
	}
	reached := make(chan struct{}, 8)
	var lookups atomic.Int32
	plane.mu.Lock()
	plane.hold = func() {
		reached <- struct{}{}
		if lookups.Add(1) == 1 {
			time.Sleep(700 * time.Millisecond)
		} else {
			time.Sleep(500 * time.Millisecond)
		}
	}
	plane.mu.Unlock()
	before, after := make(chan string, 1), make(chan string, 2)
	go func() { before <- plane.launched() }()
	<-reached // answered with "one", not received yet
	plane.set("two")
	go func() { after <- plane.launched() }()
	time.Sleep(100 * time.Millisecond)
	go func() { after <- plane.launched() }()
	if got := <-before; got != "[VALUE=one] <nil>" {
		t.Fatalf("the start before the set got %s", got)
	}
	for range cap(after) {
		if got := <-after; got != "[VALUE=two] <nil>" {
			t.Fatalf("a start after the set got %s", got)
		}
	}
	if n := lookups.Load(); n != 2 {
		t.Fatalf("%d lookups for three starts, want 2", n)
	}
}

// A lookup that gets no answer holds the starts behind it for a second, not until it gives up, and its late answer does
// not replace the newer one.
func TestAStartDoesNotWaitOutASilentLookup(t *testing.T) {
	plane := newLayerControlPlane(t)
	plane.start(t)
	reached, release := make(chan struct{}, 8), make(chan struct{})
	var lookups atomic.Int32
	plane.mu.Lock()
	plane.hold = func() {
		reached <- struct{}{}
		if lookups.Add(1) == 1 {
			<-release
		}
	}
	plane.mu.Unlock()
	before := make(chan string, 1)
	go func() { before <- plane.launched() }()
	<-reached
	plane.set("two")
	began := time.Now()
	got := plane.launched()
	took := time.Since(began)
	close(release)
	if got != "[VALUE=two] <nil>" || took > cachedLookupBudget+time.Second {
		t.Fatalf("the start behind a silent lookup got %s after %v", got, took)
	}
	<-before
	binding, _ := envinject.LaunchContextFrom(plane.launch)
	if last, ok := plane.service.lastAnswer(binding); !ok || last.err != nil || last.bundle.Layers[0].RecordSequence != 2 {
		t.Fatalf("the late answer replaced the newer one: %v, %v", ok, last.err)
	}
}

// A start on the last known ENV says so; one Paperboat answered does not.
func TestAStartOnTheHeldAnswerIsNoted(t *testing.T) {
	plane := newLayerControlPlane(t)
	plane.start(t)
	for _, silent := range []bool{false, true} {
		plane.mu.Lock()
		plane.silent = silent
		plane.mu.Unlock()
		ctx, notices := envinject.WithLaunchNotices(plane.launch)
		values, err := plane.service.EnvironmentForLaunch(ctx)
		if err != nil || !slices.Equal(values, []string{"VALUE=one"}) {
			t.Fatalf("silent=%t: %d values, %v", silent, len(values), err)
		}
		if noted := slices.Equal(notices.Codes(), []string{envinject.LaunchNoticeHeld}); noted != silent {
			t.Fatalf("silent=%t: notices %q", silent, notices.Codes())
		}
	}
}

// A machine that changed workspace uses nothing it held before, also when it was offline during the move, and keeps no
// sealed value on disk.
func TestAMovedMachineForgetsWhatItHeld(t *testing.T) {
	plane := newLayerControlPlane(t)
	hub, _, events := eventstest.Start(t, time.Hour)
	plane.service.watchMoves(hub)
	plane.start(t)
	silent := func(is bool) {
		plane.mu.Lock()
		defer plane.mu.Unlock()
		plane.silent = is
	}
	for _, offline := range []bool{false, true} {
		silent(false)
		if got := plane.launched(); got != "[VALUE=one] <nil>" || !plane.sealed(t) {
			t.Fatalf("offline=%t: a launch got %s", offline, got)
		}
		silent(true)
		if got := plane.launched(); got != "[VALUE=one] <nil>" {
			t.Fatalf("offline=%t: a launch on the held answer got %s", offline, got)
		}
		before := hub.Generation(machineevents.TopicRecipe)
		if offline {
			events.FailNext(1)
			await(t, "the wait loop did not fail", func() bool { return events.PendingFailures() == 0 })
		}
		events.Publish(machineevents.TopicRecipe)
		await(t, "the move was not heard", func() bool { return hub.Generation(machineevents.TopicRecipe) > before })
		if got := plane.launched(); strings.Contains(got, "VALUE") {
			t.Fatalf("offline=%t: a moved machine still gave out %s", offline, got)
		}
		await(t, "the sealed values are still on disk", func() bool { return !plane.sealed(t) })
		if _, err := os.Stat(plane.service.answersFile()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("offline=%t: the answers are still on disk: %v", offline, err)
		}
	}
	silent(false)
	if got := plane.launched(); got != "[VALUE=one] <nil>" {
		t.Fatalf("what it may still read is not fetched again: %s", got)
	}
}

// After a restart the kept answer counts until the machine hears that it moved meanwhile; hearing that it did not takes
// nothing away.
func TestARestartedMachineForgetsOnlyAfterAMove(t *testing.T) {
	plane := newLayerControlPlane(t)
	hear := func(hub *machineevents.Hub, events *eventstest.Plane, moves int64) {
		t.Helper()
		events.Publish(machineevents.TopicRecipe)
		await(t, "the generation was not heard", func() bool { return hub.Generation(machineevents.TopicRecipe) == moves })
	}
	const values = "[VALUE=one] <nil>"
	hub, _, events := eventstest.Start(t, time.Hour)
	plane.service.watchMoves(hub)
	hear(hub, events, 1)
	if got := plane.launched(); got != values {
		t.Fatal(got)
	}
	first := plane.service
	plane.mu.Lock()
	plane.silent = true
	plane.mu.Unlock()
	hub, _, events = eventstest.Start(t, time.Hour)
	plane.service = newLayerEnvironmentService(first.stateRoot, first.base, first.transport, first.registration, first.credentials, first.observationCredentials)
	plane.service.watchMoves(hub)
	plane.start(t)
	if got := plane.launched(); got != values {
		t.Fatalf("before anything is heard: %s", got)
	}
	hear(hub, events, 1)
	if err := plane.service.forgetRecords(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := plane.launched(); got != values || !plane.sealed(t) {
		t.Fatalf("a machine that did not move: %s", got)
	}
	hear(hub, events, 2)
	if got := plane.launched(); strings.Contains(got, "VALUE") {
		t.Fatalf("a machine that moved: %s", got)
	}
	await(t, "the sealed values are still on disk", func() bool { return !plane.sealed(t) })
	if _, err := os.Stat(plane.service.answersFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the answers are still on disk: %v", err)
	}
}

// sealed: a sealed value is on disk.
func (p *layerControlPlane) sealed(t *testing.T) bool {
	t.Helper()
	state, err := os.ReadFile(filepath.Join(p.service.stateRoot, "environment", "recipient-high-water.json"))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Contains(state, []byte(`"records":`))
}

func await(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}
