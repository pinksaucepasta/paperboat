// Package bootstrap pairs a new machine and fetches its first pb, verified against the signed release metadata.
package bootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/devicedetect"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

var (
	ErrInvalid                    = errors.New("invalid machine bootstrap")
	ErrApprovalPending            = errors.New("machine pairing approval is pending")
	ErrPairingDenied              = errors.New("machine pairing was denied")
	ErrMachineNameTaken           = errors.New("a machine with this name is already in the account")
	ErrMachineOtherAccount        = errors.New("this machine's identity is enrolled in another account")
	ErrTeamSSORequired            = errors.New("the team that owns this machine requires its SSO sign-in")
	ErrPairingExpired             = errors.New("machine pairing expired")
	ErrInstallationUnavailable    = errors.New("machine installation material is unavailable")
	ErrEnrollmentTokenExpired     = errors.New("enrollment token expired")
	ErrEnrollmentTokenUsed        = errors.New("enrollment token already used")
	ErrEnrollmentTokenInvalid     = errors.New("enrollment token revoked or invalid")
	ErrPairingPlatformUnsupported = errors.New("pairing operating system unsupported")
)

const (
	// maxBootstrapResponseBody bounds bytes retained from a server response.
	// A malformed server cannot make the client retain an unbounded body.
	maxBootstrapResponseBody = 64 << 10
	bootstrapRequestAttempts = 3
)

type Config struct {
	ServerURL, EnrollmentToken, Alias, WorkspaceRoot, Verifier, PublicIdentityKey string
	SSHUser                                                                       string
	SSHPort                                                                       uint16
	CanReuseRuntimeIdentity                                                       bool
	// ReplacesMachineID asks the server to treat this pairing as the same computer coming back
	// after a reset: it replaces that retired record (a request, never authority).
	ReplacesMachineID string
	// AliasExplicit is set when the user typed Alias (--name). A derived (hostname) alias that is taken gets the
	// next free suffix from the server; a typed one that is taken is refused.
	AliasExplicit   bool
	RuntimeVersions map[string]string
	HTTP            *http.Client
}

type Pairing struct {
	ID        string    `json:"id"`
	UserCode  string    `json:"user_code"`
	ExpiresAt time.Time `json:"expires_at"`
	// Installation is the material of a pairing its enrollment token approved; nil: WaitForMaterial asks for it.
	Installation *Material `json:"installation,omitempty"`
}

type Material struct {
	Schema                 string         `json:"schema"`
	UserMachineID          string         `json:"user_machine_id"`
	Alias                  string         `json:"alias,omitempty"` // the name the server gave the machine
	PairingID              string         `json:"pairing_id"`
	EnvironmentID          string         `json:"environment_id"`
	ControlURL             string         `json:"control_url"`
	HelperID               string         `json:"helper_id"`
	EnrollmentID           string         `json:"enrollment_id"`
	EnrollmentCredential   string         `json:"enrollment_credential"`
	ReuseIdentity          bool           `json:"reuse_identity,omitempty"`
	ExpiresAt              time.Time      `json:"expires_at"`
	HelperListenAddress    string         `json:"helper_listen_address"`
	InstallationGeneration int64          `json:"installation_generation"`
	ClientSession          *ClientSession `json:"client_session,omitempty"`
}

type ClientSession struct {
	Schema       string `json:"schema"`
	SessionID    string `json:"session_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	// ServerAuthorized marks a recipe or API-token machine session: its pb asks the server for every
	// machine action (config.Profile.ServerAuthorized).
	ServerAuthorized bool `json:"server_authorized,omitempty"`
}

func CreatePairing(ctx context.Context, config Config) (Pairing, error) {
	base, err := validate(config)
	if err != nil {
		return Pairing{}, err
	}
	fields := map[string]any{
		"enrollment_token": config.EnrollmentToken, "verifier": config.Verifier,
		"alias": strings.ToLower(config.Alias), "platform": runtime.GOOS, "architecture": runtime.GOARCH,
		"device_type": devicedetect.Detect(), "workspace_root": config.WorkspaceRoot, "runtime_versions": config.RuntimeVersions, "public_identity_key": config.PublicIdentityKey,
		"can_reuse_runtime_identity": config.CanReuseRuntimeIdentity, "alias_explicit": config.AliasExplicit,
		"ssh_user": strings.TrimSpace(config.SSHUser), "ssh_port": config.SSHPort,
	}
	if config.ReplacesMachineID != "" {
		fields["replaces_machine_id"] = config.ReplacesMachineID
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return Pairing{}, err
	}
	var pairing Pairing
	if err := request(ctx, client(config), http.MethodPost, base+"/v1/machines/pairings", body, &pairing); err != nil {
		return Pairing{}, err
	}
	if pairing.ID == "" || pairing.UserCode == "" || !serverclock.Now().UTC().Before(pairing.ExpiresAt) {
		return Pairing{}, bootstrapRequestFailure(ErrInvalid)
	}
	if pairing.Installation != nil {
		if err := checkMaterial(config, *pairing.Installation, false); err != nil {
			return Pairing{}, err
		}
	}
	return pairing, nil
}

func WaitForMaterial(ctx context.Context, config Config, expiresAt time.Time, interval time.Duration) (Material, error) {
	base, err := validate(config)
	if err != nil {
		return Material{}, err
	}
	if interval <= 0 {
		interval = 2 * time.Second
	}
	body, _ := json.Marshal(map[string]string{"verifier": config.Verifier, "public_identity_key": config.PublicIdentityKey})
	for serverclock.Now().UTC().Before(expiresAt) {
		material, err := requestMaterial(ctx, config, base, body, false)
		if err == nil {
			return material, nil
		}
		if !bootstrapOnlyOutcome(err, ErrApprovalPending) && !transientBootstrapError(err) {
			return Material{}, err
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Material{}, ctx.Err()
		case <-timer.C:
		}
	}
	return Material{}, ErrPairingExpired
}

// RecoverMaterial makes one verifier-bound renewal/replay request without
// applying the original pairing deadline. A protected paired resume journal
// can outlive that deadline after the server issued material but the client
// crashed before persisting or installing it.
func RecoverMaterial(ctx context.Context, config Config, runtimeEnrolled bool) (Material, error) {
	base, err := validate(config)
	if err != nil {
		return Material{}, err
	}
	body, _ := json.Marshal(map[string]any{"verifier": config.Verifier, "public_identity_key": config.PublicIdentityKey, "runtime_enrolled": runtimeEnrolled})
	return requestMaterial(ctx, config, base, body, runtimeEnrolled)
}

func requestMaterial(ctx context.Context, config Config, base string, body []byte, runtimeEnrolled bool) (Material, error) {
	var material Material
	if err := request(ctx, client(config), http.MethodPost, base+"/v1/machines/pairings/installation", body, &material); err != nil {
		return Material{}, err
	}
	if err := checkMaterial(config, material, runtimeEnrolled); err != nil {
		return Material{}, err
	}
	return material, nil
}

func checkMaterial(config Config, material Material, runtimeEnrolled bool) error {
	if err := validateMaterial(material, runtimeEnrolled); err != nil {
		return bootstrapRequestFailure(err)
	}
	if normalizeBootstrapURL(material.ControlURL) != normalizeBootstrapURL(config.ServerURL) {
		return bootstrapRequestFailure(fmt.Errorf("%w: control URL does not match pairing server", ErrInvalid))
	}
	return nil
}

func validateMaterial(material Material, runtimeEnrolled bool) error {
	if runtimeEnrolled && (!material.ReuseIdentity || material.ClientSession != nil) {
		return fmt.Errorf("%w: enrolled runtime recovery must preserve existing CLI credentials", ErrInvalid)
	}
	return validateMaterialFreshness(material, true, runtimeEnrolled)
}

// validateMaterialFreshness validates all server material fields. Resume
// loading skips only freshness so an expired, securely bound journal can ask
// the server for renewed material instead of being mistaken for corruption.
func validateMaterialFreshness(material Material, requireFresh, runtimeEnrolled bool) error {
	validEnrollment := material.ReuseIdentity && material.EnrollmentID == "" && material.EnrollmentCredential == "" || !material.ReuseIdentity && material.EnrollmentID != "" && len(material.EnrollmentCredential) >= 32
	validClientSession := material.ClientSession == nil && runtimeEnrolled && material.ReuseIdentity ||
		material.ClientSession != nil && validBootstrapClientSession(*material.ClientSession)
	checks := []struct {
		invalid bool
		reason  string
	}{
		{material.Schema != "paperboat.machine-installation/v1", "schema"},
		{material.UserMachineID == "", "user machine id"},
		{material.PairingID == "", "enrollment id"},
		{material.EnvironmentID == "", "environment id"},
		{material.HelperID == "", "helper id"},
		{!validBootstrapControlURL(material.ControlURL), "control URL"},
		{!validEnrollment, "enrollment credential"},
		{!validLoopbackAddress(material.HelperListenAddress), "helper listen address"},
		{material.InstallationGeneration < 1, "installation generation"},
		{!validClientSession, "client session"},
		{requireFresh && !serverclock.Now().UTC().Before(material.ExpiresAt), "expiration"},
	}
	for _, check := range checks {
		if check.invalid {
			return fmt.Errorf("%w: %s", ErrInvalid, check.reason)
		}
	}
	return nil
}

func validBootstrapControlURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.User == nil && parsed.Hostname() != "" && parsed.RawQuery == "" && parsed.Fragment == ""
}

func normalizeBootstrapURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func validBootstrapClientSession(session ClientSession) bool {
	return session.Schema == "paperboat.cli-session/v1" && boundedBootstrapValue(session.SessionID, 1, 256) &&
		boundedBootstrapValue(session.AccessToken, 32, 16<<10) && boundedBootstrapValue(session.RefreshToken, 32, 16<<10) &&
		session.TokenType == "Bearer" && session.ExpiresIn > 0 && session.ExpiresIn <= 7*24*60*60 &&
		(len(session.Scope) == 0 || boundedBootstrapValue(session.Scope, 1, 4<<10))
}

func boundedBootstrapValue(value string, minimum, maximum int) bool {
	return len(value) >= minimum && len(value) <= maximum && !strings.ContainsAny(value, "\x00\r\n")
}

// transientBootstrapError reports errors that do not carry pairing-terminal
// meaning: stalled or reset connections and timeouts. Approval polling must
// survive them instead of abandoning a pairing that is still redeemable.
func transientBootstrapError(err error) bool {
	if err == nil {
		return false
	}
	remaining := []error{err}
	seen := make(map[error]struct{})
	leaves := 0
	for visited := 0; len(remaining) > 0; visited++ {
		if visited >= 16 {
			return false
		}
		current := remaining[0]
		remaining = remaining[1:]
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if _, duplicate := seen[current]; duplicate {
				return false
			}
			seen[current] = struct{}{}
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 || len(children)+len(remaining) > 15-visited {
				return false
			}
			remaining = append(remaining, children...)
		case interface{ Unwrap() error }:
			remaining = append(remaining, wrapped.Unwrap())
		default:
			if transientBootstrapLeaf(current) {
				leaves++
				continue
			}
			return false
		}
	}
	return leaves > 0
}

func transientBootstrapLeaf(err error) bool {
	if networkErr, ok := err.(net.Error); ok && networkErr.Timeout() {
		return true
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return true
	}
	if errno, ok := err.(syscall.Errno); ok {
		return neterr.Refused(errno) || neterr.Reset(errno) || neterr.Aborted(errno) || errno == syscall.EPIPE
	}
	return false
}

func validLoopbackAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port == "" {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func ValidateWorkspace(root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return ErrInvalid
	}
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("%w: inspect workspace: %w", ErrInvalid, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalid
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("%w: resolve workspace: %w", ErrInvalid, err)
	}
	if resolved != root {
		return ErrInvalid
	}
	return nil
}

func validate(config Config) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(config.ServerURL))
	publicKey, keyErr := base64.RawURLEncoding.DecodeString(strings.TrimSpace(config.PublicIdentityKey))
	token := strings.TrimSpace(config.EnrollmentToken)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || token != "" && (len(token) < 26 || len(token) > 256) || len(config.Verifier) < 32 || strings.TrimSpace(config.Alias) == "" || keyErr != nil || len(publicKey) != ed25519.PublicKeySize {
		return "", ErrInvalid
	}
	if err := ValidateWorkspace(config.WorkspaceRoot); err != nil {
		return "", err
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func client(config Config) *http.Client {
	base := config.HTTP
	if base == nil {
		base = &http.Client{Transport: api.SharedTransport(), Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrInvalid }}
	}
	copyClient := *base
	copyClient.Transport = errorreport.TransportOperation(base.Transport, config.ServerURL, "machine_pairing")
	return &copyClient
}

// serverBusyError is a 503 database_busy/service_busy answer: the server rolled its transaction back, so the
// pairing request (its enrollment token included) was not applied and may be sent again.
type serverBusyError struct {
	retryAfter time.Duration
	err        error
}

func (e *serverBusyError) Error() string { return e.err.Error() }
func (e *serverBusyError) Unwrap() error { return e.err }

// bootstrapBusyAttempts bounds sending one pairing request again after a database_busy answer.
const bootstrapBusyAttempts = 4

// request sends one pairing request and repeats it while the server answers database_busy/service_busy, waiting
// at least its Retry-After (capped) and never after ctx ended.
func request(ctx context.Context, client *http.Client, method, target string, body []byte, output any) error {
	for attempt := 1; ; attempt++ {
		err := requestOnce(ctx, client, method, target, body, output)
		var busy *serverBusyError
		if !errors.As(err, &busy) {
			return err
		}
		if attempt == bootstrapBusyAttempts {
			return busy.err
		}
		timer := time.NewTimer(api.BusyDelay(attempt, busy.retryAfter))
		select {
		case <-ctx.Done():
			timer.Stop()
			return busy.err
		case <-timer.C:
		}
	}
}

func requestOnce(ctx context.Context, client *http.Client, method, target string, body []byte, output any) error {
	var response *http.Response
	for attempt := 0; attempt < bootstrapRequestAttempts; attempt++ {
		request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
		if err != nil {
			return bootstrapRequestFailure(err)
		}
		request.Header.Set("Content-Type", "application/json")
		var wroteRequest atomic.Bool
		trace := &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { wroteRequest.Store(true) }}
		request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
		response, err = client.Do(request)
		if err == nil {
			break
		}
		closeErr := closeBootstrapResponse(response)
		attemptErr := joinBootstrapErrors(err, closeErr)
		if ctxErr := ctx.Err(); ctxErr != nil {
			if closeErr == nil && bootstrapOnlyCause(err, ctxErr) {
				return ctxErr
			}
			return bootstrapRequestFailure(joinBootstrapErrors(ctxErr, attemptErr))
		}
		if closeErr != nil {
			return bootstrapRequestFailure(attemptErr)
		}
		// A dashboard token is single-use and CreatePairing is not itself
		// idempotent. Retry only while net/http proves that no request bytes
		// reached the connection. Once WroteRequest fires, the protected
		// verifier resume flow owns uncertain-outcome recovery.
		if wroteRequest.Load() || !transientBootstrapError(err) || attempt+1 == bootstrapRequestAttempts {
			return bootstrapRequestFailure(err)
		}
		delay := 250 * time.Millisecond << attempt
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	encoded, err := io.ReadAll(io.LimitReader(response.Body, maxBootstrapResponseBody+1))
	defer clearBytes(encoded)
	if err != nil {
		cause := err
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			cause = joinBootstrapErrors(errorreport.HTTPStatusFailure(response), cause)
		}
		closeErr := closeBootstrapResponse(response)
		failure := joinBootstrapErrors(cause, closeErr)
		observeBootstrapFailure(ctx, joinBootstrapErrors(err, closeErr))
		return bootstrapRequestFailure(failure)
	}
	if len(encoded) > maxBootstrapResponseBody {
		closeErr := closeBootstrapResponse(response)
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			failure := bootstrapServerError(ErrInvalid, response)
			if closeErr != nil {
				failure = bootstrapRequestFailure(joinBootstrapErrors(failure, closeErr))
			}
			return failure
		}
		return bootstrapRequestFailure(joinBootstrapErrors(ErrInvalid, closeErr))
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Details map[string]any `json:"details"`
			} `json:"error"`
		}
		_ = json.Unmarshal(encoded, &envelope)
		// A plan limit or an email nobody confirmed refuses pairing and enrollment with its own message and way out.
		if refused := api.AuthoredRefusal(response.StatusCode, envelope.Error.Code, envelope.Error.Details); refused != nil {
			return joinBootstrapErrors(refused, closeBootstrapResponse(response))
		}
		if refused := api.MaintenanceRefusal(response.StatusCode, envelope.Error.Code, envelope.Error.Details); refused != nil {
			return joinBootstrapErrors(refused, closeBootstrapResponse(response))
		}
		outcome := ErrInvalid
		switch envelope.Error.Code {
		case "enrollment_token_expired":
			if response.StatusCode == http.StatusGone {
				outcome = ErrEnrollmentTokenExpired
			}
		case "enrollment_token_used":
			if response.StatusCode == http.StatusConflict {
				outcome = ErrEnrollmentTokenUsed
			}
		case "enrollment_token_invalid":
			if response.StatusCode == http.StatusBadRequest {
				outcome = ErrEnrollmentTokenInvalid
			}
		case "pairing_platform_unsupported":
			if response.StatusCode == http.StatusBadRequest {
				outcome = ErrPairingPlatformUnsupported
			}
		case "machine_approval_pending", "user_machine_approval_pending":
			outcome = ErrApprovalPending
		case "machine_pairing_denied", "user_machine_pairing_denied":
			outcome = ErrPairingDenied
		case "machine_pairing_expired", "user_machine_pairing_expired":
			outcome = ErrPairingExpired
		case "machine_installation_unavailable", "user_machine_installation_unavailable":
			outcome = ErrInstallationUnavailable
		case "machine_name_conflict":
			outcome = ErrMachineNameTaken
		case "machine_identity_conflict":
			outcome = ErrMachineOtherAccount
		case "team_sso_required":
			outcome = ErrTeamSSORequired
		}
		failure := bootstrapServerError(outcome, response)
		if outcome == ErrMachineNameTaken {
			failure = RequestError{kind: outcome, cause: errors.Join(errorreport.HTTPStatusFailure(response), NameHolder{api.BoundedServerMessage(envelope.Error.Message)})}
		}
		if response.StatusCode == http.StatusServiceUnavailable && (envelope.Error.Code == "database_busy" || envelope.Error.Code == "service_busy") {
			retryAfter, _ := strconv.Atoi(response.Header.Get("Retry-After"))
			_ = closeBootstrapResponse(response)
			return &serverBusyError{retryAfter: time.Duration(min(max(retryAfter, 0), 3600)) * time.Second, err: failure}
		}
		closeErr := closeBootstrapResponse(response)
		if closeErr != nil {
			failure = bootstrapRequestFailure(joinBootstrapErrors(failure, closeErr))
		}
		return failure
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		closeErr := closeBootstrapResponse(response)
		return bootstrapRequestFailure(joinBootstrapErrors(errors.Join(ErrInvalid, err), closeErr))
	}
	if len(envelope.Data) == 0 {
		closeErr := closeBootstrapResponse(response)
		return bootstrapRequestFailure(joinBootstrapErrors(ErrInvalid, closeErr))
	}
	if err := json.Unmarshal(envelope.Data, output); err != nil {
		closeErr := closeBootstrapResponse(response)
		return bootstrapRequestFailure(joinBootstrapErrors(errors.Join(ErrInvalid, err), closeErr))
	}
	if err := closeBootstrapResponse(response); err != nil {
		observeBootstrapFailure(ctx, err)
		return bootstrapRequestFailure(err)
	}
	return nil
}

// RequestError retains the safe pairing outcome and HTTP status while keeping
// response bodies and underlying transport details private.
type RequestError struct {
	kind  error
	cause error
}

func (failure RequestError) Error() string {
	if failure.kind != nil {
		var status interface{ DiagnosticStatus() int }
		if errors.As(failure.cause, &status) {
			return fmt.Sprintf("%s (HTTP %d)", failure.kind.Error(), status.DiagnosticStatus())
		}
		return failure.kind.Error()
	}
	return "machine pairing request failed"
}

// NameHolder is the server's sentence on what has the name of ErrMachineNameTaken: "A service named nas already exists. ...". It is
// for the person's screen only, so Error leaves it out.
type NameHolder struct{ Sentence string }

func (NameHolder) Error() string { return "the server says what has the name" }

func (failure RequestError) Unwrap() error { return failure.cause }

func (failure RequestError) Is(target error) bool {
	return sameBootstrapError(failure.kind, target)
}

func (RequestError) DiagnosticStage() string         { return "control_request" }
func (RequestError) DiagnosticCode() string          { return "control_request_failed" }
func (failure RequestError) bootstrapOutcome() error { return failure.kind }

func bootstrapRequestFailure(cause error) error {
	return RequestError{cause: cause}
}

func bootstrapServerError(kind error, response *http.Response) error {
	return RequestError{kind: kind, cause: errorreport.HTTPStatusFailure(response)}
}

func closeBootstrapResponse(response *http.Response) error {
	if response == nil || response.Body == nil {
		return nil
	}
	return response.Body.Close()
}

func joinBootstrapErrors(primary, cleanup error) error {
	if primary == nil {
		return cleanup
	}
	if cleanup == nil || sameBootstrapError(primary, cleanup) {
		return primary
	}
	return errors.Join(primary, cleanup)
}

func sameBootstrapError(left, right error) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	leftType, rightType := reflect.TypeOf(left), reflect.TypeOf(right)
	return leftType == rightType && leftType.Comparable() && left == right
}

func observeBootstrapFailure(ctx context.Context, err error) {
	if err == nil || errorreport.HTTPAttemptObserved(err) {
		return
	}
	errorreport.Current().ObserveFailure(ctx, "paperboat-cli", "machine_pairing", "control_request", "control_request_failed", err)
}

func bootstrapOnlyCause(err, expected error) bool {
	return bootstrapAllLeavesMatch(err, func(leaf error) bool { return sameBootstrapError(leaf, expected) })
}

func bootstrapAllLeavesMatch(err error, matches func(error) bool) bool {
	if err == nil {
		return false
	}
	remaining := []error{err}
	seen := make(map[error]struct{})
	leaves := 0
	for visited := 0; len(remaining) > 0; visited++ {
		if visited >= 16 {
			return false
		}
		current := remaining[0]
		remaining = remaining[1:]
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if _, duplicate := seen[current]; duplicate {
				return false
			}
			seen[current] = struct{}{}
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 || len(children)+len(remaining) > 15-visited {
				return false
			}
			remaining = append(remaining, children...)
		case interface{ Unwrap() error }:
			child := wrapped.Unwrap()
			if child == nil {
				return false
			}
			remaining = append(remaining, child)
		default:
			leaves++
			if !matches(current) {
				return false
			}
		}
	}
	return leaves > 0
}

func bootstrapOnlyOutcome(err, expected error) bool {
	if err == nil {
		return false
	}
	remaining := []error{err}
	seen := make(map[error]struct{})
	outcomes := 0
	for visited := 0; len(remaining) > 0; visited++ {
		if visited >= 16 {
			return false
		}
		current := remaining[0]
		remaining = remaining[1:]
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if _, duplicate := seen[current]; duplicate {
				return false
			}
			seen[current] = struct{}{}
		}
		if failure, ok := current.(interface{ bootstrapOutcome() error }); ok {
			if !sameBootstrapError(failure.bootstrapOutcome(), expected) {
				return false
			}
			outcomes++
			continue
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 || len(children)+len(remaining) > 15-visited {
				return false
			}
			remaining = append(remaining, children...)
		case interface{ Unwrap() error }:
			child := wrapped.Unwrap()
			if child == nil {
				return false
			}
			remaining = append(remaining, child)
		default:
			return false
		}
	}
	return outcomes > 0
}

// OnlyOutcome reports whether every server outcome carried by err is one of
// expected. Server responses wrap the outcome with their HTTP diagnostic cause,
// so callers outside this package must not compare sentinels by identity.
func OnlyOutcome(err error, expected ...error) bool {
	for _, outcome := range expected {
		if err == outcome || bootstrapOnlyOutcome(err, outcome) {
			return true
		}
	}
	return false
}
