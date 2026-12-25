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
	"log"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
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
	// held is the runtime's file transfers once it runs: the server also answers which files held for apps nobody can
	// collect any more, so they do not stay until their retention ends.
	held atomic.Pointer[filetransfer.Service]
	// signIn is this machine's pb sign-in now, "" for none. The server is told when it changes: only a signed-in machine
	// is offered to hold files for an offline computer, because push hands them over with that sign-in.
	signIn      func() (string, error)
	signInKnown *string // what the server saved last
	push        func(ctx context.Context, requestID, path string) error
	pushMu      sync.Mutex
	pushes      map[string]*heldPush
	pushing     sync.WaitGroup
	pushEnded   chan struct{}   // a push ended: the wait for the next check is due anew
	lifetime    context.Context // ends the pushes at Shutdown
	cancel      context.CancelFunc
	done        chan struct{}
}

func newRevocationRefreshService(endpoint string, tokens revocationTokenSource, proofs revocationProofSource, operationID func() (string, error), cache *auth.RevocationCache, transport http.RoundTripper, interval time.Duration) (*revocationRefreshService, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || tokens == nil || proofs == nil || operationID == nil || cache == nil || transport == nil || interval <= 0 {
		return nil, ErrProductionInvalid
	}
	return &revocationRefreshService{endpoint: parsed, tokens: tokens, proofs: proofs, operationID: operationID, cache: cache, client: &http.Client{Transport: errorreport.TransportOperation(transport, parsed.String(), "revocation_refresh"), Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProductionInvalid }}, interval: interval, pushes: map[string]*heldPush{}, pushEnded: make(chan struct{}, 1), lifetime: context.Background()}, nil
}

// refresh asks which live operation credentials are revoked, in chunks of the server's bound,
// and replaces the cache with the union so every revoked live operation ends.
func (s *revocationRefreshService) refresh(ctx context.Context) error {
	live := s.cache.Live()
	var held []operationrevocation.HeldDelivery
	var heldErr error
	transfers := s.held.Load()
	if transfers != nil {
		held, heldErr = transfers.HeldDeliveries(ctx)
	}
	revoked := make([]string, 0)
	ended := map[string]bool{}
	ready := map[string]bool{}
	signIn := s.changedSignIn()
	for page := 0; page == 0 || page*operationrevocation.MaxLiveJTIs < len(live) || page*operationrevocation.MaxHeldDeliveries < len(held); page++ {
		answer, err := s.fetch(ctx, pageOf(live, page, operationrevocation.MaxLiveJTIs), pageOf(held, page, operationrevocation.MaxHeldDeliveries), signIn)
		if err != nil {
			return err
		}
		revoked = append(revoked, answer.JTIs...)
		for _, id := range answer.EndedDeliveries {
			ended[id] = true
		}
		for _, id := range answer.ReadyDeliveries {
			ready[id] = true
		}
		if answer.SignInSaved {
			s.signInKnown, signIn = signIn, nil
		}
	}
	if err := s.cache.Replace(revoked); err != nil {
		return err
	}
	if transfers != nil {
		s.pushReady(ctx, transfers, ready)
	}
	if len(ended) > 0 {
		held = slices.DeleteFunc(held, func(d operationrevocation.HeldDelivery) bool { return !ended[d.DeliveryID] })
		heldErr = errors.Join(heldErr, transfers.EndHeld(ctx, held))
	}
	if heldErr != nil { // never delays the next revocation check; the files are asked about again then
		log.Printf("files held for apps were not cleaned up: %v", heldErr)
	}
	return nil
}

// pageOf is the page'th size elements of all, empty (never nil: the server wants a list) past the end.
func pageOf[T any](all []T, page, size int) []T {
	start := min(page*size, len(all))
	return append([]T{}, all[start:min(start+size, len(all))]...)
}

type revocationAnswer struct {
	JTIs            []string `json:"jtis"`
	EndedDeliveries []string `json:"ended_deliveries"`
	ReadyDeliveries []string `json:"ready_deliveries"`
	SignInSaved     bool     `json:"sign_in_saved"`
}

// changedSignIn is this machine's sign-in when the server does not know it yet, else nil.
func (s *revocationRefreshService) changedSignIn() *string {
	if s.signIn == nil {
		return nil
	}
	now, err := s.signIn()
	if err != nil || s.signInKnown != nil && *s.signInKnown == now {
		return nil // an unreadable sign-in proves nothing; it is read again next time
	}
	return &now
}

// heldPush is the hand-over of one held send to the computer it is for, which is back.
type heldPush struct {
	running  bool
	failures int
	next     time.Time
	streak   errorreport.Streak
}

const (
	maxHeldPushes = 2 // at once; the others follow at a later check
	// heldPushAgain: a computer that got the files says so to the server within seconds. One that lost them asks again.
	heldPushAgain = 10 * time.Minute
)

// pushReady hands over what the server says can move now, each send by one pb process that resumes where the last one
// stopped.
func (s *revocationRefreshService) pushReady(ctx context.Context, transfers *filetransfer.Service, ready map[string]bool) {
	if s.push == nil {
		return
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	running := 0
	for id, push := range s.pushes {
		if push.running {
			running++
		} else if !ready[id] {
			delete(s.pushes, id)
		}
	}
	for id := range ready {
		push := s.pushes[id]
		if push == nil {
			push = &heldPush{streak: errorreport.Streak{Component: "paperboat-daemon", Operation: "inbox", Code: "file_transfer_failed"}}
			s.pushes[id] = push
		}
		if push.running || running >= maxHeldPushes || time.Now().Before(push.next) {
			continue
		}
		path, _, err := transfers.HeldSend(ctx, id)
		if err != nil {
			s.pushFailed(ctx, push, err)
			continue
		}
		push.running = true
		running++
		s.pushing.Go(func() {
			defer safego.Report()
			err := s.push(s.lifetime, id, path)
			s.pushMu.Lock()
			defer s.pushMu.Unlock()
			push.running = false
			select {
			case s.pushEnded <- struct{}{}:
			default:
			}
			if err == nil {
				push.failures, push.next = 0, time.Now().Add(heldPushAgain)
				push.streak.Succeed(s.lifetime)
				return
			}
			s.pushFailed(s.lifetime, push, err)
		})
	}
}

// pushFailed has push tried again later. pushMu is held.
func (s *revocationRefreshService) pushFailed(ctx context.Context, push *heldPush, err error) {
	if ctx.Err() == nil {
		push.streak.Fail(ctx, "delivery", err)
	}
	push.failures++
	push.next = time.Now().Add(backoff.Retry(push.failures, s.interval, revocationMaximumRetry))
}

// pushDue is how long until files that can move now are due to be handed over again; false when none are. The server
// tells of a change by an event, but not that a hand-over failed here.
func (s *revocationRefreshService) pushDue() (time.Duration, bool) {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	var next time.Time
	for _, push := range s.pushes {
		if !push.running && !push.next.IsZero() && (next.IsZero() || push.next.Before(next)) { // one never tried waits for a running one to end
			next = push.next
		}
	}
	return max(time.Until(next), time.Second), !next.IsZero()
}

// waitForCheck waits as next does and also ends when a push ended. It reports false when ctx ended.
func (s *revocationRefreshService) waitForCheck(ctx context.Context, next func(context.Context, time.Duration) bool, wait time.Duration) bool {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer safego.Report()
		select {
		case <-s.pushEnded:
			cancel()
		case <-waiting.Done():
		}
	}()
	return next(waiting, wait) || ctx.Err() == nil
}

func (s *revocationRefreshService) fetch(ctx context.Context, live []string, held []operationrevocation.HeldDelivery, signIn *string) (revocationAnswer, error) {
	operationID, err := s.operationID()
	if err != nil || len(operationID) < 8 || len(operationID) > 128 {
		return revocationAnswer{}, errors.Join(ErrProductionInvalid, err)
	}
	body, err := json.Marshal(struct {
		ActiveJTIs     []string                           `json:"active_jtis"`
		HeldDeliveries []operationrevocation.HeldDelivery `json:"held_deliveries,omitempty"`
		SignedIn       *string                            `json:"signed_in_session,omitempty"`
	}{ActiveJTIs: live, HeldDeliveries: held, SignedIn: signIn})
	if err != nil {
		return revocationAnswer{}, err
	}
	token, err := s.tokens.Token(ctx)
	if err != nil || token == "" || len(token) > 16<<10 {
		return revocationAnswer{}, errors.Join(ErrProductionInvalid, err)
	}
	proof, err := s.proofs.Proof(ctx, operationID, http.MethodPost, s.endpoint.Path, body)
	if err != nil || len(proof) == 0 || len(proof) > 16<<10 {
		return revocationAnswer{}, errors.Join(ErrProductionInvalid, err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return revocationAnswer{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return revocationAnswer{}, err
	}
	defer response.Body.Close()
	encoded, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 || len(encoded) > 1<<20 {
		return revocationAnswer{}, errors.Join(ErrProductionInvalid, err)
	}
	var document revocationAnswer
	if wirejson.Decode(encoded, &document) != nil {
		return revocationAnswer{}, ErrProductionInvalid
	}
	return document, nil
}

// revocationMaximumRetry caps the wait between failed revocation refreshes.
const revocationMaximumRetry = 5 * time.Minute

func (s *revocationRefreshService) Start(context.Context) error {
	if s.cancel != nil {
		return ErrProductionInvalid
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done, s.lifetime = cancel, make(chan struct{}), ctx
	go func() {
		defer safego.Report()
		defer close(s.done)
		defer s.pushing.Wait()
		failures := 0
		// While refreshes fail the last list stays in force: live operations revoked since keep running until a
		// refresh lands (best effort, as Teleport's default locking mode, lib/services/watcher.go); new ones need a
		// fresh credential of at most 5 minutes, which the server no longer mints.
		streak := errorreport.Streak{Component: "paperboat-daemon", Operation: "revocation_refresh", Code: "control_request_failed"}
		for {
			attemptCtx, attemptCancel := context.WithTimeout(ctx, 10*time.Second)
			err := s.refresh(attemptCtx)
			attemptCancel()
			wait, next := s.interval, s.events.Wait
			if err != nil {
				if ctx.Err() == nil {
					streak.Fail(ctx, "control_request", err)
				}
				// A failing server is not asked again at the steady interval by every host at once.
				failures++
				wait, next = backoff.Retry(failures, s.interval, revocationMaximumRetry), s.events.Retry
			} else {
				failures = 0
				streak.Succeed(ctx)
				if due, ok := s.pushDue(); ok {
					wait, next = due, s.events.Retry
				}
			}
			if !s.waitForCheck(ctx, next, wait) {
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
