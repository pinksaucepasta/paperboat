//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
)

// ShellEnvironmentPath serves managed ENV to `pb env hook` shells started
// outside Paperboat (plain ssh, VS Code Remote-SSH). It lives on the
// loopback worker service behind the owner-only local control token, so only
// the unix user that owns this runtime can call it.
const ShellEnvironmentPath = "/v1/shell-environment"

// ShellEnvironmentLaunchPath serves the same ENV to a command that starts now (`pb env run`): Paperboat is asked every
// time, as for pb exec, so a value set just before is used and a withdrawn one is not. Only shell startup uses the copy.
const ShellEnvironmentLaunchPath = ShellEnvironmentPath + "/launch"

// ShellEnvironmentNamesPath serves only the names of the same ENV (`pb env names`), never values.
const ShellEnvironmentNamesPath = ShellEnvironmentPath + "/names"

// EnvironmentName is one variable a command here receives: its name and the layer it comes from.
type EnvironmentName struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
}

// errEnvironmentNamesDisabled: the workspace turned off "Commands on machines can list ENV names".
var errEnvironmentNamesDisabled = errors.New("the workspace does not let commands on machines list ENV names")

// shellEnvironmentTTL bounds how long a delivered set is reused without the
// control plane. Values stay in this process's memory only.
const shellEnvironmentTTL = 60 * time.Second

// shellEnvironmentFailureTTL keeps a failed delivery (no network, pending)
// answering at once, so only the first shell after it waits for the timeout.
const shellEnvironmentFailureTTL = 30 * time.Second

const shellEnvironmentTimeout = 5 * time.Second

// ownerShellEnvironment is the runtime's ENV source for its own account. The
// actor is always the installation's recipient account: a local caller can
// never read another account's values, even one that may launch here.
type ownerShellEnvironment interface {
	// OwnerShellEnvironment's fresh is false for the last answer kept while Paperboat was unreachable.
	OwnerShellEnvironment(ctx context.Context, workspace, account string) (values []string, fresh bool, err error)
	OwnerEnvironmentNames(ctx context.Context, workspace, account string) ([]EnvironmentName, error)
	// moves changes when this machine changes workspace: what was kept before that is not used.
	moves() int64
}

type shellEnvironmentHandler struct {
	source ownerShellEnvironment
	token  string
	now    func() time.Time
	mu     sync.Mutex
	cached map[string]*shellEnvironmentEntry
}

// shellEnvironmentEntry is one fetch: done closes when values/err are set.
type shellEnvironmentEntry struct {
	done    chan struct{}
	values  []string
	err     error
	expires time.Time
	moves   int64
}

type shellEnvironmentRequest struct {
	WorkspaceID string `json:"workspace_id"`
	AccountID   string `json:"account_id"`
}

func newShellEnvironmentHandler(source ownerShellEnvironment, token string) http.Handler {
	if source == nil || strings.TrimSpace(token) == "" {
		return nil
	}
	return &shellEnvironmentHandler{source: source, token: token, now: time.Now, cached: map[string]*shellEnvironmentEntry{}}
}

func (h *shellEnvironmentHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.token)) != 1 {
		writeShellEnvironmentError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodPost {
		writeShellEnvironmentError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	in, err := decodeShellEnvironmentRequest(r.Body)
	if err != nil {
		writeShellEnvironmentError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if r.URL.Path == ShellEnvironmentNamesPath {
		h.serveNames(w, r, in)
		return
	}
	if r.URL.Path == ShellEnvironmentLaunchPath {
		h.serveLaunch(w, r, in)
		return
	}
	values, err := h.environment(r.Context(), in)
	if err != nil {
		WriteShellEnvironmentFailure(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"values": values}})
}

// serveLaunch also says when Paperboat did not answer and the values are the last known ones (held).
func (h *shellEnvironmentHandler) serveLaunch(w http.ResponseWriter, r *http.Request, in shellEnvironmentRequest) {
	ctx, cancel := context.WithTimeout(r.Context(), shellEnvironmentTimeout)
	defer cancel()
	values, fresh, err := h.source.OwnerShellEnvironment(ctx, in.WorkspaceID, in.AccountID)
	if err != nil {
		WriteShellEnvironmentFailure(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"values": values, "held": !fresh && len(values) > 0}})
}

// WriteShellEnvironmentFailure answers a shell-environment request that failed with err: another account, a
// final refusal (typed by kind, so pb never falls back to a local copy), or a delivery that may still come.
func WriteShellEnvironmentFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, errShellEnvironmentAccount) {
		writeShellEnvironmentError(w, http.StatusForbidden, "account_mismatch")
		return
	}
	if kind, ok := environmentAccessEnded(err); ok {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": envinject.ShellEnvironmentAccessEnded, "kind": kind}})
		return
	}
	writeShellEnvironmentError(w, http.StatusServiceUnavailable, envinject.LaunchNoticeFor(err))
}

// environmentAccessEnded types Paperboat's final refusal to deliver this machine's ENV from the typed answer the
// runtime holds: 403 forbidden, 404 not_found_or_forbidden (what the ENV host paths answer for a removed machine),
// 400 invalid_grant, or the terminal refusal of the machine credential's renewal (a 401 the renewal could not
// fix). Any other 403 (team_entitlement_required, team_sso_required, a proxy's), another 404 (deploy skew), a bare
// 401 (the next renewal may fix it), a 5xx, an outage or a pending delivery is not.
func environmentAccessEnded(err error) (string, bool) {
	if errors.Is(err, enrollment.ErrRenewalRefused) {
		return envinject.AccessUnauthorized, true
	}
	kind := ""
	walkErrors(err, func(e error) bool { // a final answer anywhere in a joined tree wins over the others
		refusal, ok := e.(*api.APIError)
		if !ok || refusal == nil {
			return false
		}
		switch {
		case refusal.Status == http.StatusForbidden && refusal.Code == "forbidden":
			kind = envinject.AccessNoAccess
		case refusal.Status == http.StatusNotFound && refusal.Code == "not_found_or_forbidden":
			kind = envinject.AccessRemoved
		case refusal.Status == http.StatusBadRequest && refusal.Code == "invalid_grant":
			kind = envinject.AccessRevoked
		}
		return kind != ""
	})
	return kind, kind != ""
}

// walkErrors visits err and everything it wraps, joined trees included, until visit returns true.
func walkErrors(err error, visit func(error) bool) bool {
	if err == nil {
		return false
	}
	if visit(err) {
		return true
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if walkErrors(inner, visit) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return walkErrors(wrapped.Unwrap(), visit)
	}
	return false
}

// serveNames answers with names only. It is not cached, so turning the setting off applies at the next call.
func (h *shellEnvironmentHandler) serveNames(w http.ResponseWriter, r *http.Request, in shellEnvironmentRequest) {
	ctx, cancel := context.WithTimeout(r.Context(), shellEnvironmentTimeout)
	defer cancel()
	names, err := h.source.OwnerEnvironmentNames(ctx, in.WorkspaceID, in.AccountID)
	switch {
	case errors.Is(err, errEnvironmentNamesDisabled):
		writeShellEnvironmentError(w, http.StatusForbidden, "names_listing_disabled")
	case err != nil:
		WriteShellEnvironmentFailure(w, err)
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"names": names}})
	}
}

var errShellEnvironmentAccount = errors.New("shell environment account is not this runtime's account")

func (h *shellEnvironmentHandler) environment(ctx context.Context, in shellEnvironmentRequest) ([]string, error) {
	entry := h.entry(in)
	select {
	case <-entry.done:
		return entry.values, entry.err
	case <-ctx.Done():
		return nil, &envinject.DeliveryError{Cause: ctx.Err()}
	}
}

// entry returns the cached or in-flight fetch for one request, starting a
// fetch that outlives a caller who gives up so its answer is cached.
func (h *shellEnvironmentHandler) entry(in shellEnvironmentRequest) *shellEnvironmentEntry {
	key := in.WorkspaceID + "\x00" + in.AccountID
	h.mu.Lock()
	defer h.mu.Unlock()
	moves := h.source.moves()
	if entry := h.cached[key]; entry != nil && entry.moves == moves {
		select {
		case <-entry.done:
			if h.now().Before(entry.expires) {
				return entry
			}
		default:
			return entry
		}
	}
	entry := &shellEnvironmentEntry{done: make(chan struct{}), moves: moves}
	h.cached[key] = entry
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), shellEnvironmentTimeout)
		defer cancel()
		values, fresh, err := h.source.OwnerShellEnvironment(ctx, in.WorkspaceID, in.AccountID)
		h.mu.Lock()
		entry.values, entry.err = values, err
		entry.expires = h.now().Add(shellEnvironmentTTL)
		if err != nil || !fresh { // a kept answer is asked for again as soon as a failure would be
			entry.expires = h.now().Add(shellEnvironmentFailureTTL)
		}
		h.mu.Unlock()
		close(entry.done)
	}()
	return entry
}

func decodeShellEnvironmentRequest(body io.Reader) (shellEnvironmentRequest, error) {
	var in shellEnvironmentRequest
	raw, err := io.ReadAll(io.LimitReader(body, 1025))
	if err != nil || len(raw) > 1024 {
		return in, envinject.ErrInvalidSnapshot
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil || decoder.More() {
		return in, envinject.ErrInvalidSnapshot
	}
	if _, ok := envinject.LaunchContextFrom(envinject.WithLaunchContext(context.Background(), in.WorkspaceID, in.AccountID)); !ok || in.WorkspaceID == "" { // this loopback request names its workspace
		return in, envinject.ErrInvalidSnapshot
	}
	return in, nil
}

func writeShellEnvironmentError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code}})
}

// ownerLaunchContext is the shared start of every owner request: the installation's own account only.
func (s *layerEnvironmentService) ownerLaunchContext(ctx context.Context, workspace, account string) (context.Context, error) {
	if s == nil || s.isClosed() {
		return nil, envinject.ErrNotReady
	}
	s.restoreAnswers(ctx)
	err := s.registerLayerRecipient(ctx)
	s.mu.RLock()
	owner := s.layerRecipient.RecipientAccount
	s.mu.RUnlock()
	// While Paperboat does not answer the owner known from before the restart gets the answers kept from then.
	if err != nil && (owner == "" || !environmentUnanswered(err)) {
		return nil, &envinject.DeliveryError{Cause: err}
	}
	if owner == "" || owner != account {
		return nil, errShellEnvironmentAccount
	}
	return envinject.WithLaunchContext(ctx, workspace, owner), nil
}

// OwnerShellEnvironment resolves the installation account's own ENV for one
// workspace, exactly as a launch by that account would receive it.
func (s *layerEnvironmentService) OwnerShellEnvironment(ctx context.Context, workspace, account string) ([]string, bool, error) {
	launch, err := s.ownerLaunchContext(ctx, workspace, account)
	if err != nil {
		return nil, false, err
	}
	var answer layerEnvironmentNames
	values, err := s.layerEnvironment(launch, &answer)
	return values, answer.Fresh, err
}

// OwnerEnvironmentNames lists the names (never values) that launch would receive and the layer each comes
// from. It refuses when the workspace has turned name listing off.
func (s *layerEnvironmentService) OwnerEnvironmentNames(ctx context.Context, workspace, account string) ([]EnvironmentName, error) {
	launch, err := s.ownerLaunchContext(ctx, workspace, account)
	if err != nil {
		return nil, err
	}
	var names layerEnvironmentNames
	values, err := s.layerEnvironment(launch, &names)
	if err != nil {
		return nil, err
	}
	if !names.Listable {
		return nil, errEnvironmentNamesDisabled
	}
	out := make([]EnvironmentName, 0, len(values))
	for _, entry := range values { // already sorted by name
		name, _, _ := strings.Cut(entry, "=")
		out = append(out, EnvironmentName{Name: name, Scope: names.Scopes[name]})
	}
	return out, nil
}
