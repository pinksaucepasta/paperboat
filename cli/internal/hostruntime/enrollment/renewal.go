package enrollment

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

type RenewingTokenConfig struct {
	ControlURL  string
	StateRoot   string
	Transport   http.RoundTripper
	RenewBefore time.Duration
	Timeout     time.Duration
	Clock       func() time.Time
	OperationID func() (string, error)
	Metrics     interface {
		Record(string, float64, map[string]string) error
	}
}

type RenewingTokenSource struct {
	config   RenewingTokenConfig
	endpoint *url.URL
	client   *http.Client
	// rejected is a credential a caller reported refused (401); the next Token renews it by proof at once.
	rejected atomic.Pointer[string]
}

// CredentialRejected records that the control plane refused credential, so the next Token renews it.
func (s *RenewingTokenSource) CredentialRejected(credential string) {
	if s != nil && credential != "" {
		s.rejected.Store(&credential)
	}
}

func NewRenewingTokenSource(config RenewingTokenConfig) (*RenewingTokenSource, error) {
	base, err := url.Parse(config.ControlURL)
	if err != nil {
		return nil, enrollmentFailure{classification: ErrInvalid, cause: err}
	}
	if base.Scheme != "https" || base.User != nil || base.Hostname() == "" || base.RawQuery != "" || base.Fragment != "" || config.StateRoot == "" || config.Transport == nil || config.OperationID == nil {
		return nil, ErrInvalid
	}
	if config.RenewBefore == 0 {
		config.RenewBefore = 10 * time.Minute
	}
	if config.Timeout == 0 {
		config.Timeout = 15 * time.Second
	}
	if config.Clock == nil {
		// Expiry and the renewal proof are judged by the server, so they use its clock (F21-02).
		config.Clock = func() time.Time { return serverclock.Now().UTC() }
	}
	if config.RenewBefore <= 0 || config.RenewBefore >= time.Hour || config.Timeout <= 0 || config.Timeout > 30*time.Second {
		return nil, ErrInvalid
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/v1/helper-identity-renewals"
	return &RenewingTokenSource{config: config, endpoint: base, client: &http.Client{Transport: errorreport.TransportOperation(config.Transport, base.String(), "identity_renewal"), CheckRedirect: func(*http.Request, []*http.Request) error { return errEnrollmentRedirect }}}, nil
}

func (s *RenewingTokenSource) Token(ctx context.Context) (string, error) {
	if rejected := s.rejected.Load(); rejected != nil {
		if current, err := LoadRuntimeIdentityForRenewal(s.config.StateRoot, s.config.Clock().UTC()); err == nil && current.Credential == *rejected {
			token, err := s.token(ctx, true)
			if err == nil {
				s.rejected.Store(nil)
			}
			return token, err
		}
	}
	return s.token(ctx, false)
}

// Renew renews the runtime credential now, proving possession of the machine key alone: it recovers a
// credential the server stopped accepting (a withdrawn signing key) even before its expiry.
func (s *RenewingTokenSource) Renew(ctx context.Context) (string, error) {
	return s.token(ctx, true)
}

func (s *RenewingTokenSource) token(ctx context.Context, force bool) (token string, resultErr error) {
	attemptCtx, cancel := context.WithTimeout(ctx, s.config.Timeout)
	defer cancel()
	defer func() {
		if resultErr != nil && s.config.Metrics != nil {
			if metricErr := s.config.Metrics.Record("paperboat_runtime_renewal_failures_total", 1, nil); metricErr != nil {
				errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "identity_renewal", "diagnostic_storage", "diagnostic_storage_unavailable", metricErr)
			}
		}
	}()
	if err := attemptCtx.Err(); err != nil {
		return "", unavailableEnrollment(err)
	}
	now := s.config.Clock().UTC()
	current, err := LoadRuntimeIdentityForRenewal(s.config.StateRoot, now)
	if err != nil {
		return "", unavailableEnrollment(err)
	}
	if !force && s.fresh(current, now) {
		if err := attemptCtx.Err(); err != nil {
			return "", unavailableEnrollment(err)
		}
		return current.Credential, nil
	}
	if renewalRefused(s.config.StateRoot, current) {
		return "", refusedRenewalError()
	}
	retry := backoffFor(s.config.StateRoot)
	if err := retry.wait(); err != nil {
		return "", err
	}
	releaseRenewalLock, err := lockRuntimeIdentityRenewal(attemptCtx, s.config.StateRoot)
	if err != nil {
		return "", unavailableEnrollment(err)
	}
	defer func() {
		if releaseErr := releaseRenewalLock(); releaseErr != nil {
			token = ""
			resultErr = unavailableEnrollment(errors.Join(resultErr, releaseErr))
		}
	}()
	if err := attemptCtx.Err(); err != nil {
		return "", unavailableEnrollment(err)
	}
	// Another process may have refreshed the shared identity while this source
	// waited. Read under the account-wide lock before creating a second renewal.
	now = s.config.Clock().UTC()
	current, err = LoadRuntimeIdentityForRenewal(s.config.StateRoot, now)
	if err != nil {
		return "", unavailableEnrollment(err)
	}
	if !force && s.fresh(current, now) {
		if err := attemptCtx.Err(); err != nil {
			return "", unavailableEnrollment(err)
		}
		return current.Credential, nil
	}
	if renewalRefused(s.config.StateRoot, current) {
		return "", refusedRenewalError()
	}
	operationID, err := s.config.OperationID()
	if err != nil {
		return "", unavailableEnrollment(err)
	}
	if len(operationID) < 8 || len(operationID) > 128 {
		return "", ErrInvalid
	}
	body, _ := json.Marshal(struct {
		OperationID string `json:"operation_id"`
	}{operationID})
	proof, err := (ProofSource{StateRoot: s.config.StateRoot, Clock: s.config.Clock}).renewalProof(operationID, http.MethodPost, s.endpoint.Path, body)
	if err != nil {
		return "", unavailableEnrollment(err)
	}
	request, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, s.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return "", unavailableEnrollment(err)
	}
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		if ctx.Err() == nil { // the caller giving up is not the control plane failing
			retry.fail(err, 0, false)
		}
		return "", unavailableEnrollment(err)
	}
	encoded, err := readEnrollmentResponse(response)
	if err != nil {
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			err = errors.Join(errorreport.HTTPStatusFailure(response), err)
		}
		retry.fail(err, retryAfter(response, time.Now()), false)
		return "", unavailableEnrollment(err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		refusal := errorreport.HTTPStatusFailure(response)
		if response.StatusCode == http.StatusUnauthorized && !serverclock.Skewed(response, time.Now()) {
			// Terminal: the machine was removed or its credential revoked. Recorded in the state root against this
			// credential; no process attempts a renewal for it again (renewalRefused), and the daemon reads as refused.
			// A 401 whose Date is a minute or more off our clock is not terminal: the proof may have been signed with
			// a wrong clock, serverclock corrects the next one from this answer, and the retry below is transient.
			recordRenewalRefusal(ctx, s.config.StateRoot, current, refusal)
			return "", renewalRefusedError{refusal}
		}
		// A clock answer (a skewed 401, a 400 clock_skew) corrected serverclock: the first one is retried at once.
		clockAnswer := response.StatusCode == http.StatusUnauthorized || (response.StatusCode == http.StatusBadRequest && bytes.Contains(encoded, []byte(`"clock_skew"`)))
		retry.fail(refusal, retryAfter(response, time.Now()), clockAnswer)
		if response.StatusCode == http.StatusForbidden {
			// The observed refusal is the error: it is how the daemon tells a revoked machine (signed out
			// now) from a control plane it cannot reach.
			return "", refusal
		}
		return "", unavailableEnrollment(refusal)
	}
	var envelope struct {
		Data RuntimeIdentity `json:"data"`
	}
	if err := decodeResponseJSON(encoded, &envelope); err != nil {
		return "", unavailableEnrollment(err)
	}
	renewed := envelope.Data
	renewed.Version = 1
	renewed.KeyID = current.KeyID
	if renewed.HelperID != current.HelperID || renewed.EnvironmentID != current.EnvironmentID || len(renewed.Credential) < 32 || !renewed.ExpiresAt.After(current.ExpiresAt) {
		return "", ErrInvalid
	}
	if err := writeIdentity(s.config.StateRoot, renewed); err != nil {
		return "", unavailableEnrollment(err)
	}
	retry.succeed(s.config.StateRoot)
	return renewed.Credential, nil
}

// fresh reports whether the stored credential can be used without renewal: it is not near expiry and
// was stored for the current installation generation (stg-m1: an install moved the generation and the
// carrier was refused with 401 for 35 min, until the scheduled renewal).
func (s *RenewingTokenSource) fresh(current RuntimeIdentity, now time.Time) bool {
	if !current.ExpiresAt.After(now.Add(s.config.RenewBefore)) {
		return false
	}
	// 0 is a credential stored before the machine had a registration (its first enrollment) or by an
	// older build: its generation is unknown, so only expiry renews it. Renewing it at once added a
	// renewal to every fresh pair.
	return current.InstallationGeneration == 0 || current.InstallationGeneration == registeredGeneration(s.config.StateRoot)
}

var _ interface {
	Token(context.Context) (string, error)
} = (*RenewingTokenSource)(nil)
