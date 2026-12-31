//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// layerControlAnswer reads a control-plane answer: the body of a 200 (or why it could not be read), or the
// refusal typed by status and code. A refusal whose body cannot be read whole is a failure that may pass, never
// a refusal built from part of it.
func layerControlAnswer(response *http.Response, limit int64) ([]byte, error) {
	raw, err := readLayerControlBody(response, limit)
	if response.StatusCode == http.StatusOK {
		return raw, err
	}
	if err != nil {
		return nil, layerControlResponseFailure{cause: errors.Join(envinject.ErrNotReady, err)}
	}
	return nil, layerControlRefusal(response.StatusCode, raw)
}

// layerControlRefusal is the control plane refusing an ENV request: a pending delivery for launches
// (ErrNotReady, as before), typed by status and code so the shell environment tells a final refusal (see
// environmentAccessEnded) from one that may pass.
func layerControlRefusal(status int, raw []byte) error {
	var envelope struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	refusal := &api.APIError{Status: status}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Error != nil {
		refusal.Code = envelope.Error.Code
	}
	return errors.Join(envinject.ErrNotReady, refusal)
}

// environmentUnanswered reports a failure that says nothing about this machine's ENV: Paperboat was not reached, was too
// busy or broken to answer (429, 5xx), or its refusal could not be read. A final refusal is always an answer.
func environmentUnanswered(err error) bool {
	if _, ended := environmentAccessEnded(err); err == nil || ended {
		return false
	}
	return envinject.LaunchNoticeFor(err) == envinject.LaunchNoticeOffline || walkErrors(err, func(e error) bool {
		if refusal, ok := e.(*api.APIError); ok && refusal != nil {
			return refusal.Status == http.StatusTooManyRequests || refusal.Status >= http.StatusInternalServerError
		}
		unread, ok := e.(layerControlResponseFailure)
		return ok && errors.Is(unread, envinject.ErrNotReady)
	})
}

type layerControlResponseFailure struct{ cause error }

func (layerControlResponseFailure) Error() string {
	return "Environment control response could not be read or verified. Retry when the control plane is reachable; pending observations remain available for retry."
}
func (e layerControlResponseFailure) Unwrap() error { return e.cause }

func readLayerControlBody(response *http.Response, limit int64) ([]byte, error) {
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, limit+1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return nil, layerControlResponseFailure{cause: errors.Join(envinject.ErrInvalidSnapshot, readErr, closeErr)}
	}
	if int64(len(raw)) > limit {
		return nil, envinject.ErrInvalidSnapshot
	}
	return raw, nil
}

// layerEnvironmentNames says which names a launch would receive, from which layer, and whether the
// workspace lets commands on machines list them.
type layerEnvironmentNames struct {
	Listable bool
	Scopes   map[string]string
	// Fresh: the values come from Paperboat's answer to this lookup, not the last answer kept while it was unreachable.
	Fresh bool
}

func (s *layerEnvironmentService) layerEnvironmentForLaunch(ctx context.Context) ([]string, error) {
	return s.layerEnvironment(ctx, nil)
}

// layerEnvironment is the delivery a launch gets; names, when set, also receives the names' layers and
// the workspace's names setting.
func (s *layerEnvironmentService) layerEnvironment(ctx context.Context, names *layerEnvironmentNames) (values []string, err error) {
	defer func() {
		if err != nil {
			err = &envinject.DeliveryError{Cause: err}
		}
	}()
	binding, ok := envinject.LaunchContextFrom(ctx)
	if !ok || s == nil || s.isClosed() {
		return nil, envinject.ErrNotReady
	}
	bundle, fresh, err := s.currentLayerContext(ctx, binding)
	if names != nil {
		names.Fresh = fresh
	}
	if err != nil {
		return nil, err
	}
	if binding.WorkspaceID == "" { // the machine's own workspace: take what the server picked, and nothing malformed
		resolved, ok := envinject.LaunchContextFrom(envinject.WithLaunchContext(ctx, bundle.WorkspaceID, binding.ActorAccountID))
		if !ok || resolved.WorkspaceID == "" {
			return nil, envinject.ErrInvalidSnapshot
		}
		binding = resolved
	}
	s.layerMu.Lock()
	defer s.layerMu.Unlock()
	if s.isClosed() {
		return nil, envinject.ErrNotReady
	}
	if names != nil {
		names.Listable = bundle.NamesListable
	}
	// A fresh authorized empty context has no ENV to decrypt or apply. Preserve
	// existing rollback floors for a later assigned source without opening them.
	if len(bundle.Layers) == 0 {
		expected := s.layerRecipient
		recipient := bundle.Recipient
		if bundle.WorkspaceID != binding.WorkspaceID || bundle.ActorAccountID != binding.ActorAccountID || bundle.MachineID != s.registration.MachineID || recipient.RecipientAccount != expected.RecipientAccount || recipient.MachineID != expected.MachineID || recipient.InstallationGeneration != expected.InstallationGeneration || recipient.HostKeyGeneration != expected.HostKeyGeneration || recipient.HostPublic != expected.HostPublic || (binding.WorkspaceID == "personal" && binding.ActorAccountID != expected.RecipientAccount) {
			return nil, envinject.ErrInvalidSnapshot
		}
		return []string{}, nil
	}
	if err := s.openLayers(); err != nil {
		return nil, err
	}
	var scopes map[string]string
	values, scopes, err = s.layers.EnvironmentWithScopes(ctx, binding, bundle)
	if names != nil {
		names.Scopes = scopes
	}
	if fresh { // otherwise Paperboat did not answer this lookup: observations stay durable for the next one that it does
		s.reportLayers(ctx, s.layers)
	} else if err == nil && len(values) > 0 {
		envinject.NoteLaunch(ctx, envinject.LaunchNoticeHeld)
	}
	return values, err
}

// openLayers opens the store of sealed values once. The caller holds layerMu.
func (s *layerEnvironmentService) openLayers() error {
	if s.layers != nil {
		return nil
	}
	keys, err := productionEnvironmentKeySourceForState(s.stateRoot, s.registration)
	if err != nil {
		return err
	}
	marker, ok := keys.(environmentkey.LayerGenesisMarker)
	if !ok {
		return environmentkey.ErrUnavailable
	}
	s.layers, err = envinject.NewLayerStore(envinject.LayerConfig{Path: filepath.Join(s.stateRoot, "environment", "recipient-high-water.json"), Issuer: strings.TrimRight(s.base.String(), "/"), AccountID: s.layerRecipient.RecipientAccount, MachineID: s.registration.MachineID, InstallationGeneration: uint64(s.registration.InstallationGeneration), Keys: keys, Marker: marker, Records: s, Kept: s.keptLayers})
	return err
}

// reportLayers tells Paperboat which layers this machine applied. The report is already saved with the layers, so no
// launch waits for it: a running service sends it after the launch, one report at a time, and what is not acknowledged
// goes with the next runtime observation. A service that was never started (pairing) sends it before it returns, since
// nothing of it runs afterwards.
func (s *layerEnvironmentService) reportLayers(ctx context.Context, store *envinject.LayerStore) {
	send := func(ctx context.Context) {
		if err := s.flushLayerObservations(ctx, store); err != nil && ctx.Err() == nil && !errorreport.HTTPAttemptObserved(err) {
			errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "environment_observation", "control_request", "control_request_failed", err)
		}
	}
	s.mu.RLock()
	started := s.run != nil
	// One that has not begun yet reads this launch's report too. Shutdown sets closed under this lock, so it waits for
	// every report begun here.
	if started && !s.closed && s.reportQueued.CompareAndSwap(false, true) {
		s.reports.Go(func() { defer safego.Report(); send(s.run) })
	}
	s.mu.RUnlock()
	if !started {
		send(ctx)
	}
}

// cachedLookupBudget is how long a launch waits for a fresh layer context when the host already holds the last one
// Paperboat sent for that launch context; a healthy lookup takes well under a second.
const cachedLookupBudget = time.Second

// layerAnswer is what Paperboat last answered for a launch context: a layer context, or a refusal (pending delivery).
type layerAnswer struct {
	bundle api.VaultLayerContext
	err    error
	order  uint64 // the lookup's
	moves  int64  // when the lookup was sent: an answer from before a move is not used (current)
	// restored: from before this process started, so it may be old; a launch gives Paperboat its whole budget first.
	restored bool
}

// current: the machine has not changed workspace since. One from before a restart counts until this process hears where
// the machine is.
func (a layerAnswer) current(moves int64) bool {
	return a.moves == moves || a.restored && moves == 0
}

// layerLookup is one layer-context request, shared by every launch of the same launch context that came before it was
// sent. A launch that comes while it runs waits for next: the running one may have been answered before a change that
// `pb env set` has already confirmed.
type layerLookup struct {
	sent   chan struct{} // closed when it is sent
	done   chan struct{}
	bundle api.VaultLayerContext
	err    error
	order  uint64       // of sending
	moves  int64        // at sending
	next   *layerLookup // guarded by lookupMu
}

func newLayerLookup() *layerLookup {
	return &layerLookup{sent: make(chan struct{}), done: make(chan struct{})}
}

// currentLayerContext returns the layer context for a launch and whether Paperboat answered it now. When Paperboat
// does not answer in time (known down, or a silently dead connection) the launch gets Paperboat's last answer for the
// same launch context (its layer context, or its refusal), and the request keeps running to refresh it. Prior art:
// tailscale keeps running on its last network map while control is unreachable
// (ipn/ipnlocal/netmapcache/netmapcache.go). Only an outage falls back to the last answer (environmentUnanswered).
// Every other launch waits for the answer: no machine-events topic moves when an ENV value or key changes, so a
// held answer cannot be known to be current, and any validity would let a start miss a value just set or a withdrawn grant.
// The last answers outlive a restart of the host process (environment_answers.go).
func (s *layerEnvironmentService) currentLayerContext(ctx context.Context, binding envinject.LaunchContext) (api.VaultLayerContext, bool, error) {
	// The lookup outlives the launch that starts it, so a launch already cancelled must not start one.
	if err := ctx.Err(); err != nil {
		return api.VaultLayerContext{}, false, err
	}
	// Paperboat refused this machine's credential for good (it must pair again): its last answer is not served (P-21).
	if enrollment.RenewalRefused(s.stateRoot, time.Now().UTC()) {
		return api.VaultLayerContext{}, false, fmt.Errorf("Paperboat refused this machine's credential: %w", enrollment.ErrRenewalRefused)
	}
	s.restoreAnswers(ctx)
	s.lookupMu.Lock()
	last, cached := s.lastAnswerLocked(binding)
	if controlKnownDown(s.transport) { // no ENV lookup waits out a control plane the host's own requests just failed to reach
		s.lookupMu.Unlock()
		if cached {
			return last.bundle, false, last.err
		}
		return api.VaultLayerContext{}, false, controlDownError{}
	}
	lookup := newLayerLookup()
	if running := s.lookups[binding]; running == nil {
		s.sendLayerLookup(context.WithoutCancel(ctx), binding, lookup)
	} else {
		if running.next == nil {
			running.next = lookup
		}
		lookup = running.next
	}
	s.lookupMu.Unlock()
	select {
	case <-lookup.sent: // at most cachedLookupBudget: see runLayerLookup
	case <-ctx.Done():
		return api.VaultLayerContext{}, false, ctx.Err()
	}
	budget := environmentBudget(s.transport)
	if last, cached = s.lastAnswer(binding); cached && !last.restored {
		budget = min(budget, cachedLookupBudget)
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-lookup.done:
		if lookup.err == nil {
			return lookup.bundle, true, nil
		}
		if environmentUnanswered(lookup.err) {
			if last, cached := s.lastAnswer(binding); cached {
				return last.bundle, false, last.err
			}
		}
		return api.VaultLayerContext{}, false, lookup.err
	case <-timer.C:
		if last, cached := s.lastAnswer(binding); cached { // read now: another lookup may have brought a newer one meanwhile
			return last.bundle, false, last.err
		}
		return api.VaultLayerContext{}, false, context.DeadlineExceeded
	case <-ctx.Done():
		return api.VaultLayerContext{}, false, ctx.Err()
	}
}

func (s *layerEnvironmentService) lastAnswer(binding envinject.LaunchContext) (layerAnswer, bool) {
	s.lookupMu.Lock()
	defer s.lookupMu.Unlock()
	return s.lastAnswerLocked(binding)
}

func (s *layerEnvironmentService) lastAnswerLocked(binding envinject.LaunchContext) (layerAnswer, bool) {
	last, ok := s.lastLayers[binding]
	if !ok || !last.current(s.moves()) {
		return layerAnswer{}, false
	}
	return last, true
}

// sendLayerLookup sends lookup as the running one for binding. The caller holds lookupMu.
func (s *layerEnvironmentService) sendLayerLookup(launch context.Context, binding envinject.LaunchContext, lookup *layerLookup) {
	if s.lookups == nil {
		s.lookups = map[envinject.LaunchContext]*layerLookup{}
	}
	s.lookups[binding] = lookup
	s.lookupOrder++
	lookup.order, lookup.moves = s.lookupOrder, s.moves()
	close(lookup.sent)
	go s.runLayerLookup(launch, environmentBudget(s.transport), binding, lookup)
}

// releaseLayerLookup lets later launches send their own lookup, and sends the one already waited for. The caller
// holds lookupMu.
func (s *layerEnvironmentService) releaseLayerLookup(launch context.Context, binding envinject.LaunchContext, lookup *layerLookup) {
	if s.lookups[binding] != lookup {
		return
	}
	delete(s.lookups, binding)
	if lookup.next != nil {
		s.sendLayerLookup(launch, binding, lookup.next)
	}
}

// runLayerLookup registers the recipient when needed and fetches the layer context, bounded by budget, then records
// Paperboat's answer for binding. Launches wait behind it until it ends, or for cachedLookupBudget when it is slow.
func (s *layerEnvironmentService) runLayerLookup(launch context.Context, budget time.Duration, binding envinject.LaunchContext, lookup *layerLookup) {
	ctx, cancel := context.WithTimeout(launch, budget)
	defer cancel()
	slow := time.AfterFunc(cachedLookupBudget, func() {
		s.lookupMu.Lock()
		defer s.lookupMu.Unlock()
		s.releaseLayerLookup(launch, binding, lookup)
	})
	defer slow.Stop()
	lookup.err = s.registerLayerRecipient(ctx)
	if lookup.err == nil {
		lookup.bundle, lookup.err = s.fetchLayerContext(ctx, binding)
	}
	s.lookupMu.Lock()
	// a refusal (pending, or final) is an answer; a failure to read or verify one is not, and must not replace a good answer.
	// A later good answer replaces a kept refusal the same way, so a user added back to the workspace is seen at once.
	// A slow lookup's answer never replaces that of one sent after it.
	_, ended := environmentAccessEnded(lookup.err)
	answered := lookup.err == nil || ended || envinject.LaunchNoticeFor(lookup.err) == envinject.LaunchNoticePending && !environmentUnanswered(lookup.err)
	if answered && lookup.order > s.lastLayers[binding].order {
		if s.lastLayers == nil {
			s.lastLayers = map[envinject.LaunchContext]layerAnswer{}
		}
		s.lastLayers[binding] = layerAnswer{bundle: lookup.bundle, err: lookup.err, order: lookup.order, moves: lookup.moves}
	}
	s.lookupMu.Unlock()
	if answered {
		s.saveAnswers()
	}
	s.lookupMu.Lock()
	defer s.lookupMu.Unlock()
	close(lookup.done)
	s.releaseLayerLookup(launch, binding, lookup)
}

// fetchLayerContext asks the control plane what this launch's layers are. It holds no lock: one round
// trip per exec start must not queue behind the others (32 starts at 0.65 s RTT took 21 s serialized).
func (s *layerEnvironmentService) fetchLayerContext(ctx context.Context, binding envinject.LaunchContext) (api.VaultLayerContext, error) {
	path := "/v1/environment/hosts/" + url.PathEscape(s.registration.MachineID) + "/layers"
	operation, err := uuid.NewRandom()
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	operationID := "operation_" + operation.String()
	body, err := json.Marshal(struct {
		OperationID    string `json:"operation_id"`
		WorkspaceID    string `json:"workspace_id"`
		ActorAccountID string `json:"actor_account_id"`
	}{operationID, binding.WorkspaceID, binding.ActorAccountID})
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	token, err := s.credentials.Token(ctx)
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	proof, err := s.credentials.Proof(ctx, operationID, http.MethodPost, path, body)
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base.ResolveReference(&url.URL{Path: path}).String(), bytes.NewReader(body))
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Idempotency-Key", operationID)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Cache-Control", "no-store")
	client := &http.Client{Transport: s.transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProductionInvalid }}
	response, err := client.Do(request)
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	raw, err := layerControlAnswer(response, 1<<20)
	if err != nil {
		return api.VaultLayerContext{}, err
	}
	var envelope struct {
		Data *api.VaultLayerContext `json:"data"`
	}
	if decodeErr := json.Unmarshal(raw, &envelope); decodeErr != nil {
		return api.VaultLayerContext{}, layerControlResponseFailure{cause: errors.Join(envinject.ErrInvalidSnapshot, decodeErr)}
	}
	if envelope.Data == nil {
		return api.VaultLayerContext{}, envinject.ErrInvalidSnapshot
	}
	return *envelope.Data, nil
}

func (s *layerEnvironmentService) FlushLayerObservations(ctx context.Context) error {
	if ctx == nil || s == nil || s.isClosed() {
		return envinject.ErrNotReady
	}
	s.layerMu.Lock()
	store := s.layers
	s.layerMu.Unlock()
	if store == nil {
		return nil
	}
	return s.flushLayerObservations(ctx, store)
}

// flushLayerObservations sends the saved reports, one flush at a time. It must not hold layerMu: launches take it.
func (s *layerEnvironmentService) flushLayerObservations(ctx context.Context, store *envinject.LayerStore) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.reportQueued.Store(false)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reports, err := store.PendingObservations(ctx)
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		return nil
	}
	workspaces := map[string][]api.VaultLayerObservation{}
	for _, report := range reports {
		workspaces[report.WorkspaceID] = append(workspaces[report.WorkspaceID], report)
	}
	names := make([]string, 0, len(workspaces))
	for workspace := range workspaces {
		names = append(names, workspace)
	}
	sort.Strings(names)
	var failures []error
	for _, workspace := range names {
		pending := workspaces[workspace]
		for len(pending) > 0 {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			n := min(len(pending), 128)
			if err := s.sendLayerObservationBatch(ctx, store, pending[:n]); err != nil {
				failures = append(failures, err)
			}
			pending = pending[n:]
		}
	}
	return errors.Join(failures...)
}

func (s *layerEnvironmentService) sendLayerObservationBatch(ctx context.Context, store *envinject.LayerStore, reports []api.VaultLayerObservation) error {
	if s.observationCredentials == nil {
		return ErrProductionInvalid
	}
	if len(reports) == 0 || len(reports) > 128 {
		return envinject.ErrInvalidSnapshot
	}
	reportBytes, err := json.Marshal(reports)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(reportBytes)
	operationID := "operation_layer_" + hex.EncodeToString(digest[:])
	body, err := json.Marshal(struct {
		OperationID  string                      `json:"operation_id"`
		Observations []api.VaultLayerObservation `json:"observations"`
	}{operationID, reports})
	if err != nil {
		return err
	}
	path := "/v1/environment/hosts/" + url.PathEscape(s.registration.MachineID) + "/layer-observations"
	token, err := s.observationCredentials.Token(ctx)
	if err != nil {
		return err
	}
	proof, err := s.observationCredentials.Proof(ctx, operationID, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base.ResolveReference(&url.URL{Path: path}).String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Idempotency-Key", operationID)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-store")
	client := &http.Client{Transport: s.transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProductionInvalid }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	raw, bodyErr := readLayerControlBody(response, 4096)
	if response.StatusCode != http.StatusOK {
		var statusErr error = &api.APIError{Status: response.StatusCode, Code: "environment_observation_failed", Message: "The ENV observation report was not accepted. The durable report remains pending for retry."}
		if errorreport.HTTPAttemptObserved(errorreport.HTTPStatusFailure(response)) {
			statusErr = errorreport.RecordedHTTPFailure(statusErr)
		}
		if bodyErr != nil {
			return layerControlResponseFailure{cause: errors.Join(statusErr, bodyErr)}
		}
		return statusErr
	}
	if bodyErr != nil {
		return bodyErr
	}
	var ack struct {
		Data struct {
			OperationID string `json:"operation_id"`
			Accepted    bool   `json:"accepted"`
		} `json:"data"`
	}
	if decodeErr := json.Unmarshal(raw, &ack); decodeErr != nil {
		return layerControlResponseFailure{cause: errors.Join(envinject.ErrInvalidSnapshot, decodeErr)}
	}
	if ack.Data.OperationID != operationID || !ack.Data.Accepted {
		return envinject.ErrInvalidSnapshot
	}
	return store.AcknowledgeObservations(ctx, reports)
}

// registerLayerRecipient enrolls only the installation recipient key. It neither
// requires a Personal vault nor downloads an account-wide plaintext projection.
func (s *layerEnvironmentService) registerLayerRecipient(ctx context.Context) error {
	// The boot-time registration loop holds this for its whole request (15 s on an unreachable control plane): a launch
	// waits only as long as its own budget instead of queueing behind it.
	select {
	case s.refresh <- struct{}{}:
		defer func() { <-s.refresh }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.RLock()
	registered := s.layerRegistered
	s.mu.RUnlock()
	if registered {
		return nil
	}
	if s.isClosed() {
		return envinject.ErrNotReady
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	keys, err := productionEnvironmentKeySourceForState(s.stateRoot, s.registration)
	if err != nil {
		return err
	}
	material, err := keys.Load(ctx)
	if err != nil {
		return err
	}
	defer material.Destroy()
	public, err := material.Public()
	if err != nil {
		return err
	}
	operation, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	operationID := "operation_" + operation.String()
	body, err := json.Marshal(struct {
		OperationID            string `json:"operation_id"`
		InstallationGeneration uint64 `json:"installation_generation"`
		HostKeyGeneration      uint64 `json:"host_key_generation"`
		HostPublic             string `json:"host_public"`
	}{operationID, uint64(s.registration.InstallationGeneration), material.Generation, base64.RawURLEncoding.EncodeToString(public[:])})
	if err != nil {
		return err
	}
	path := "/v1/environment/hosts/" + url.PathEscape(s.registration.MachineID) + "/key"
	token, err := s.credentials.Token(ctx)
	if err != nil {
		return err
	}
	proof, err := s.credentials.Proof(ctx, operationID, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base.ResolveReference(&url.URL{Path: path}).String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Idempotency-Key", operationID)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-store")
	client := &http.Client{Transport: s.transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProductionInvalid }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	raw, err := layerControlAnswer(response, 4096)
	if err != nil {
		if response.StatusCode == http.StatusOK {
			return envinject.ErrInvalidSnapshot
		}
		return err
	}
	var envelope struct {
		Data *api.VaultLayerRecipient `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Data == nil {
		return envinject.ErrInvalidSnapshot
	}
	recipient := *envelope.Data
	if recipient.RecipientAccount == "" || s.registration.AccountID != "" && recipient.RecipientAccount != s.registration.AccountID || recipient.MachineID != s.registration.MachineID || recipient.InstallationGeneration != uint64(s.registration.InstallationGeneration) || recipient.HostKeyGeneration != material.Generation || recipient.HostPublic != base64.RawURLEncoding.EncodeToString(public[:]) || recipient.DeliveryGeneration != 0 || recipient.DocumentID != "" || recipient.FenceGeneration != 0 {
		return envinject.ErrInvalidSnapshot
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return envinject.ErrNotReady
	}
	s.layerRecipient = recipient
	s.layerRegistered = true
	return nil
}

// VaultRecordPage uses the machine proof path and exact fresh launch actor. The
// server reauthorizes all queried coordinates against that machine context.
func (s *layerEnvironmentService) VaultRecordPage(ctx context.Context, binding envinject.LaunchContext, source api.VaultLayerSource, after, through uint64, cursor string) (api.VaultRecordsPage, error) {
	var out api.VaultRecordsPage
	if s == nil || s.isClosed() || source.WorkspaceID != binding.WorkspaceID {
		return out, envinject.ErrNotReady
	}
	path := "/v1/environment/layers/" + url.PathEscape(s.registration.MachineID) + "/records"
	q := url.Values{"workspace": {binding.WorkspaceID}, "actor_account_id": {binding.ActorAccountID}, "owner_kind": {source.OwnerKind}, "owner_id": {source.OwnerID}, "source_machine_id": {source.MachineID}, "after_sequence": {strconv.FormatUint(after, 10)}, "through_sequence": {strconv.FormatUint(through, 10)}, "limit": {strconv.Itoa(connectorprotocol.MaximumVaultRecordsPageSize)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	operation, err := uuid.NewRandom()
	if err != nil {
		return out, err
	}
	operationID := "operation_" + operation.String()
	token, err := s.credentials.Token(ctx)
	if err != nil {
		return out, err
	}
	proof, err := s.credentials.Proof(ctx, operationID, http.MethodGet, path, nil)
	if err != nil {
		return out, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base.ResolveReference(&url.URL{Path: path, RawQuery: q.Encode()}).String(), nil)
	if err != nil {
		return out, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Idempotency-Key", operationID)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-store")
	client := &http.Client{Transport: s.transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProductionInvalid }}
	response, err := client.Do(request)
	if err != nil {
		return out, err
	}
	raw, err := readLayerControlBody(response, connectorprotocol.MaximumVaultRecordsPageWireBytes)
	if err != nil {
		return out, err
	}
	if response.StatusCode != http.StatusOK {
		var rejected struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &rejected)
		if rejected.Error.Code == "record_snapshot_required" {
			return out, &api.APIError{Status: response.StatusCode, Code: "record_snapshot_required", Message: "Encrypted ENV history expired; a complete snapshot is required."}
		}
		// Not typed: the records path answers per layer source (404 not_found_or_forbidden for a deleted source, 403
		// forbidden for one team scope), so no refusal here says this machine's access ended.
		return out, envinject.ErrNotReady
	}
	var envelope struct {
		Data *api.VaultRecordsPage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Data == nil {
		return out, envinject.ErrInvalidSnapshot
	}
	return *envelope.Data, nil
}
