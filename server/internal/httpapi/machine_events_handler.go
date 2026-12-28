package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

const machineEventsBodyLimit = 4 << 10

// MachineEventsPath is held open for up to machineevents.MaxWait, so the request timeout does not apply.
const MachineEventsPath = "/v1/machine-events/wait"

// MachineEventsAnswerHeader carries the signed answer (typ mint.MachineEventsType) to every wait, 200 or 204.
// The body is unchanged, so clients that predate the header keep working.
const MachineEventsAnswerHeader = "X-Paperboat-Events-Answer"

type machineEventSigner interface {
	SignMachineEvents(mint.MachineEventsAnswer) (string, error)
}

// MachineEventSigning signs each wait answer with the trust key the host already verifies, naming the public
// API origin as issuer. Prior art: tailscale control/controlclient/map.go (one long-poll per node that answers
// with the changes since its last map, PeersChanged/PeersRemoved in tailcfg MapResponse); ours answers with
// generations and signs the answer, so "nothing changed" is an authenticated statement too.
type MachineEventSigning struct {
	signer machineEventSigner
	issuer string
}

// NewMachineEventSigning requires the signer and the issuer; without them an answer could not be authenticated.
func NewMachineEventSigning(signer machineEventSigner, issuer string) (MachineEventSigning, error) {
	if signer == nil || strings.TrimSpace(issuer) == "" {
		return MachineEventSigning{}, errors.New("machine event signing needs a signer and an issuer")
	}
	return MachineEventSigning{signer: signer, issuer: issuer}, nil
}

// sign returns the signed answer for one wait, bound to the exact request body it answers.
func (s MachineEventSigning) sign(machineID string, body []byte, changed map[string]int64) (string, error) {
	if s.signer == nil {
		return "", errors.New("machine event signing is not configured")
	}
	sum := sha256.Sum256(body)
	return s.signer.SignMachineEvents(mint.MachineEventsAnswer{Issuer: s.issuer, MachineID: machineID, RequestSHA256: hex.EncodeToString(sum[:]), Topics: changed, IssuedAt: time.Now().UTC()})
}

// machineWaitVerifier is controlplane.EnrollmentService: the check of a machine's own wait.
type machineWaitVerifier interface {
	VerifyMachineWait(context.Context, string, []byte, string, string, []byte) (controlplane.MachineRequestClaims, error)
}

type machineEventWaiter interface {
	Wait(ctx context.Context, machineID string, known map[string]int64, maxWait time.Duration) (map[string]int64, error)
}

// machinePresenceToucher records that a machine's held wait is alive: the wait is its presence signal (Tailscale's
// map long-poll, headscale hscontrol/poll.go), so an idle machine does not need to post observations to stay online.
type machinePresenceToucher interface {
	TouchMachinePresence(ctx context.Context, machineID string) error
}

type machineEventsRequest struct {
	Topics map[string]int64 `json:"topics"`
}

type machineEventsResponse struct {
	Topics map[string]int64 `json:"topics"`
}

// machineEventsWait answers a host that waits for changes to what it caches. The host sends the
// generation it last saw per topic; the answer is 200 with the topics that moved past it as soon as
// there are any, or 204 after 30 seconds without a change. It carries no data, only generations.
// Authentication is the renewable machine identity and a detached proof, as for other host calls.
func machineEventsWait(waiter machineEventWaiter, identities machineWaitVerifier, signing MachineEventSigning, presence machinePresenceToucher) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, body, ok := readMachineEventsRequest(w, r, machineevents.ValidTopic)
		if !ok {
			return
		}
		proofValues := r.Header.Values("X-Paperboat-Machine-Proof")
		identityValues := r.Header.Values("X-Paperboat-Machine-Identity")
		operationValues := r.Header.Values("Idempotency-Key")
		if len(proofValues) != 1 || len(identityValues) != 1 || len(operationValues) != 1 || strings.TrimSpace(operationValues[0]) == "" {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_required", "A current machine identity is required.", "unchanged", false, "reauthenticate")
			return
		}
		proof, err := base64url.Decode(strings.TrimSpace(proofValues[0]))
		if err != nil || len(proof) == 0 {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The machine identity could not be verified.", "unchanged", false, "reauthenticate")
			return
		}
		claims, err := identities.VerifyMachineWait(r.Context(), strings.TrimSpace(identityValues[0]), proof, r.Method, r.URL.Path, body)
		if err != nil {
			writeMachineProofFailure(w, r, err, "machine_identity_invalid", "The machine identity could not be verified.")
			return
		}
		if claims.MachineID == "" || claims.OperationID != strings.TrimSpace(operationValues[0]) {
			logHTTPRejection(r, http.StatusForbidden, "machine_events_forbidden", nil)
			writeTunnelAPIError(w, r, http.StatusForbidden, "machine_events_forbidden", "This machine cannot wait for events.", "unchanged", false, "use_authorized_host")
			return
		}
		if presence != nil {
			// A failed touch must not fail the wait: the observation heartbeat still refreshes presence.
			if err := presence.TouchMachinePresence(r.Context(), claims.MachineID); err != nil && r.Context().Err() == nil {
				slog.WarnContext(r.Context(), "machine events wait could not record presence", "machine_id", claims.MachineID, "error", err)
			}
		}
		answerMachineEvents(w, r, waiter, signing, claims.MachineID, body, request)
	}
}

// readMachineEventsRequest validates the request framing shared by both ways of authenticating.
func readMachineEventsRequest(w http.ResponseWriter, r *http.Request, validTopic func(string) bool) (machineEventsRequest, []byte, bool) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeTunnelAPIError(w, r, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json.", "unchanged", false, "fix_request")
		return machineEventsRequest{}, nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, machineEventsBodyLimit+1))
	if err != nil || len(body) == 0 || len(body) > machineEventsBodyLimit {
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_request", "Machine events request is invalid.", "unchanged", false, "fix_request")
		return machineEventsRequest{}, nil, false
	}
	var request machineEventsRequest
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields() // every client sends only "topics"
	if decoder.Decode(&request) != nil || decoder.Decode(&struct{}{}) != io.EOF || request.Topics == nil {
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_request", "Machine events request is invalid.", "unchanged", false, "fix_request")
		return machineEventsRequest{}, nil, false
	}
	for name, generation := range request.Topics {
		if !validTopic(name) || generation < 0 {
			writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_request", "Machine events request is invalid.", "unchanged", false, "fix_request")
			return machineEventsRequest{}, nil, false
		}
	}
	return request, body, true
}

// statusClientClosedRequest is logged when the client hung up before the server answered.
const statusClientClosedRequest = 499

func answerMachineEvents(w http.ResponseWriter, r *http.Request, waiter machineEventWaiter, signing MachineEventSigning, machineID string, body []byte, request machineEventsRequest) {
	changed, err := waiter.Wait(r.Context(), machineID, request.Topics, machineevents.MaxWait)
	if err != nil {
		if errors.Is(err, r.Context().Err()) {
			// The host went away before the answer: record it as such, not as a silent 200.
			w.WriteHeader(statusClientClosedRequest)
			return
		}
		writeTunnelAPIError(w, r, http.StatusServiceUnavailable, "events_unavailable", "Machine events are temporarily unavailable.", "unchanged", true, "retry", err)
		return
	}
	answer, err := signing.sign(machineID, body, changed)
	if err != nil {
		writeTunnelAPIError(w, r, http.StatusServiceUnavailable, "events_unavailable", "Machine events are temporarily unavailable.", "unchanged", true, "retry", err)
		return
	}
	w.Header().Set(MachineEventsAnswerHeader, answer)
	logMachineEventsAnswer(r, machineID, request.Topics, changed)
	if len(changed) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, machineEventsResponse{Topics: changed})
}

// machineEventsWaitForUser is the same wait for the signed-in CLI daemon, which holds the user's
// credential rather than a machine identity (system-scope installs keep that under root's state).
// The user may wait only on a machine of their own account.
func machineEventsWaitForUser(machines machineLookup, waiter machineEventWaiter, signing MachineEventSigning) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		request, body, ok := readMachineEventsRequest(w, r, machineevents.ValidTopic)
		if !ok {
			return
		}
		machine, err := machines.Get(r.Context(), principal.User.ID, r.PathValue("machine_id"))
		if errors.Is(err, usermachines.ErrNotFound) || err == nil && machine.Reach != nil {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		answerMachineEvents(w, r, waiter, signing, machine.ID, body, request)
	}
}

// AccountEventsPath is the signed-in account's own wait (the phone app holds one): the same long poll as a machine's,
// for the account topics (machineevents.ValidAccountTopic) of everything the account lists. Like Tailscale's single map
// poll per node (control/controlclient/map.go), it answers only which topics moved, so the client re-reads just those.
const AccountEventsPath = "/v1/account/events/wait"

type accountEventWaiter interface {
	WaitAccount(ctx context.Context, account string, known map[string]int64, maxWait time.Duration) (map[string]int64, error)
}

// accountEventsWait answers 200 with the topics whose generation differs from the caller's, or 204 after
// machineevents.MaxWait. The account is the authenticated principal's: nothing in the request names another. It covers
// the whole account, never a workspace, so a workspace selector is refused, and so is an API token (directly or as a
// session started from one): a token is pinned to a workspace this answer would not honor.
// accountPresence is what a phone's presence hangs on (metering.RuntimeRepository), by its sign-in's session id.
type accountPresence interface {
	TouchMachinePresence(ctx context.Context, id string) error
	ForgetPresence(id string)
}

func accountEventsWait(waiter accountEventWaiter, presence accountPresence) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if principal.APIToken != nil || principal.Client != nil && principal.Client.APITokenID != "" {
			writeError(w, r, http.StatusForbidden, "device_session_required", "Account events are for a signed-in app; API tokens cannot use them.")
			return
		}
		if r.URL.Query().Has("workspace") {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Account events cover the whole account; remove the workspace selector.")
			return
		}
		request, _, ok := readMachineEventsRequest(w, r, machineevents.ValidAccountTopic)
		if !ok {
			return
		}
		// A phone's wait is its presence, as a machine's events wait is; a sign-in that is no phone's matches nothing.
		if presence != nil && principal.Client != nil {
			_ = presence.TouchMachinePresence(r.Context(), principal.Client.SessionID) // only records it in memory
		}
		changed, err := waiter.WaitAccount(r.Context(), principal.User.ID, request.Topics, machineevents.MaxWait)
		if err != nil {
			if errors.Is(err, machineevents.ErrTooManyWaits) {
				w.Header().Set("Retry-After", "5")
				writeError(w, r, http.StatusTooManyRequests, "account_events_limit", "This account already holds the most event waits it may. Close the other app or wait a few seconds.")
				return
			}
			if errors.Is(err, r.Context().Err()) {
				w.WriteHeader(statusClientClosedRequest)
				return
			}
			writeTunnelAPIError(w, r, http.StatusServiceUnavailable, "events_unavailable", "Account events are temporarily unavailable.", "unchanged", true, "retry", err)
			return
		}
		if len(changed) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, machineEventsResponse{Topics: changed})
	}
}

// MachineListEventsPath is the console's wait for a change to the signed-in person's machine list, in any workspace.
const MachineListEventsPath = "/v1/machines/events"

const maxInventoryGeneration = 64

type inventoryEventWaiter interface {
	WaitInventory(ctx context.Context, account, session, known string, maxWait time.Duration) (string, error)
}

type browserSessionChecker interface {
	SessionActive(ctx context.Context, userID, sessionID string) (bool, error)
}

// machineListEvents answers with the generation of the caller's machine list only, never machines: at once when it is not
// the one sent, else when it changes or after machineevents.MaxInventoryWait. The account is the session's own, so what
// it hears is what GET /v1/machines may show it. The session is checked again before the answer: it may have ended since.
func machineListEvents(waiter inventoryEventWaiter, sessions browserSessionChecker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		principal, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		known := r.URL.Query()["generation"]
		if len(known) > 1 || len(known) == 1 && len(known[0]) > maxInventoryGeneration {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Send at most one generation, as the last answer gave it.")
			return
		}
		generation, err := waiter.WaitInventory(r.Context(), principal.User.ID, principal.Session.ID, strings.Join(known, ""), machineevents.MaxInventoryWait)
		if errors.Is(err, machineevents.ErrTooManyWaits) {
			w.Header().Set("Retry-After", "5")
			writeError(w, r, http.StatusTooManyRequests, "account_events_limit", "This account already holds the most event waits it may. Close another tab or wait a few seconds.")
			return
		}
		active := false
		if err == nil {
			active, err = sessions.SessionActive(r.Context(), principal.User.ID, principal.Session.ID)
		}
		if err != nil {
			if r.Context().Err() != nil {
				w.WriteHeader(statusClientClosedRequest)
				return
			}
			w.Header().Set("Retry-After", "5")
			writeError(w, r, http.StatusServiceUnavailable, "events_unavailable", "Machine events are temporarily unavailable.", err)
			return
		}
		if !active {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"generation": generation}})
	}
}

// isMachineEventsWait reports whether path is one of the long-held event waits.
func isMachineEventsWait(path string) bool {
	if path == MachineEventsPath || path == AccountEventsPath {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/v1/machines/")
	return ok && strings.HasSuffix(rest, "/events/wait") && !strings.Contains(strings.TrimSuffix(rest, "/events/wait"), "/")
}

// NewMachineEventsHandler mounts the host's event wait on the machine identity verifier.
func NewMachineEventsHandler(waiter machineEventWaiter, identities machineWaitVerifier, signing MachineEventSigning, presence machinePresenceToucher) (http.Handler, error) {
	if waiter == nil || identities == nil || signing.signer == nil || presence == nil {
		return nil, errors.New("machine events dependencies are required")
	}
	return machineEventsWait(waiter, identities, signing, presence), nil
}

// machineEventsAnswers counts 200 answers so one in machineEventsAnswerSample is logged.
var machineEventsAnswers atomic.Uint64

const machineEventsAnswerSample = 20

// logMachineEventsAnswer samples which topic answered a wait and the generation the host sent against the current one,
// to find answers without a real move. The machine is named by a short hash only.
func logMachineEventsAnswer(r *http.Request, machineID string, known, changed map[string]int64) {
	if len(changed) == 0 || machineEventsAnswers.Add(1)%machineEventsAnswerSample != 0 {
		return
	}
	sum := sha256.Sum256([]byte(machineID))
	for topic, current := range changed {
		slog.InfoContext(r.Context(), "machine_events_answer", "machine", hex.EncodeToString(sum[:4]), "topic", topic, "known", known[topic], "current", current)
	}
}
