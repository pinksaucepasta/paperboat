//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
	"github.com/pinksaucepasta/paperboat/shared/wirejson"
)

type revocationTokenSource interface {
	Token(context.Context) (string, error)
}
type revocationProofSource interface {
	Proof(context.Context, string, string, string, []byte) ([]byte, error)
}

type revocationRefreshService struct {
	endpoint    *url.URL
	tokens      revocationTokenSource
	proofs      revocationProofSource
	operationID func() (string, error)
	cache       *auth.RevocationCache
	client      *http.Client
	interval    time.Duration
	// events wakes a refresh when access changed on the server; nil means interval polling only.
	events *machineevents.Subscription
	cancel context.CancelFunc
	done   chan struct{}
}

func newRevocationRefreshService(endpoint string, tokens revocationTokenSource, proofs revocationProofSource, operationID func() (string, error), cache *auth.RevocationCache, transport http.RoundTripper, interval time.Duration) (*revocationRefreshService, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || tokens == nil || proofs == nil || operationID == nil || cache == nil || transport == nil || interval <= 0 {
		return nil, ErrProductionInvalid
	}
	return &revocationRefreshService{endpoint: parsed, tokens: tokens, proofs: proofs, operationID: operationID, cache: cache, client: &http.Client{Transport: errorreport.TransportOperation(transport, parsed.String(), "revocation_refresh"), Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProductionInvalid }}, interval: interval}, nil
}

// refresh asks which live operation credentials are revoked, in chunks of the server's bound,
// and replaces the cache with the union so every revoked live operation ends.
func (s *revocationRefreshService) refresh(ctx context.Context) error {
	live := s.cache.Live()
	revoked := make([]string, 0)
	for start := 0; start == 0 || start < len(live); start += operationrevocation.MaxLiveJTIs {
		chunk, err := s.fetch(ctx, live[start:min(start+operationrevocation.MaxLiveJTIs, len(live))])
		if err != nil {
			return err
		}
		revoked = append(revoked, chunk...)
	}
	return s.cache.Replace(revoked)
}

func (s *revocationRefreshService) fetch(ctx context.Context, live []string) ([]string, error) {
	operationID, err := s.operationID()
	if err != nil || len(operationID) < 8 || len(operationID) > 128 {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	body, err := json.Marshal(struct {
		ActiveJTIs []string `json:"active_jtis"`
	}{ActiveJTIs: live})
	if err != nil {
		return nil, err
	}
	token, err := s.tokens.Token(ctx)
	if err != nil || token == "" || len(token) > 16<<10 {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	proof, err := s.proofs.Proof(ctx, operationID, http.MethodPost, s.endpoint.Path, body)
	if err != nil || len(proof) == 0 || len(proof) > 16<<10 {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	encoded, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 || len(encoded) > 1<<20 {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	var document struct {
		JTIs []string `json:"jtis"`
	}
	if wirejson.Decode(encoded, &document) != nil {
		return nil, ErrProductionInvalid
	}
	return document.JTIs, nil
}

// revocationMaximumRetry caps the wait between failed revocation refreshes.
const revocationMaximumRetry = 5 * time.Minute

func (s *revocationRefreshService) Start(context.Context) error {
	if s.cancel != nil {
		return ErrProductionInvalid
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(s.done)
		failures := 0
		// While refreshes fail the last list stays in force: live operations revoked since keep running until a
		// refresh lands (best effort, as Teleport's default locking mode, lib/services/watcher.go); new ones need a
		// fresh credential of at most 5 minutes, which the server no longer mints.
		streak := errorreport.Streak{Component: "paperboat-daemon", Operation: "revocation_refresh", Code: "control_request_failed"}
		for {
			attemptCtx, attemptCancel := context.WithTimeout(ctx, 10*time.Second)
			err := s.refresh(attemptCtx)
			attemptCancel()
			wait := s.interval
			if err != nil {
				if ctx.Err() == nil {
					streak.Fail(ctx, "control_request", err)
				}
				// A failing server is not asked again at the steady interval by every host at once.
				failures++
				wait = backoff.Retry(failures, s.interval, revocationMaximumRetry)
			} else {
				failures = 0
				streak.Succeed(ctx)
			}
			if !s.events.Wait(ctx, wait) {
				return
			}
		}
	}()
	return nil
}

func (s *revocationRefreshService) Shutdown(ctx context.Context) error {
	if s.cancel == nil {
		return nil
	}
	s.cancel()
	select {
	case <-s.done:
		s.cancel, s.done = nil, nil
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
