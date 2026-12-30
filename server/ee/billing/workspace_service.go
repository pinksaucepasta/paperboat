package billing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"hash/fnv"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type WorkspaceService struct {
	store            *db.DB
	stripe           StripeClient
	key              string
	topupMaxQuantity int
	portals          PortalConfigurations
	mail             config.TransactionalMail
}

var ErrProductChanged = errors.New("billing product price changed")

var ErrInvalidProductPage = errors.New("invalid billing product page")

var ErrStripeUnavailable = errors.New("stripe billing provider is not configured")
var ErrWorkspaceEncryptionUnavailable = errors.New("workspace billing encryption key is not configured")
var ErrWorkspaceOperationFailed = errors.New("workspace billing operation definitively failed")
var ErrStripeOperationExpired = errors.New("stripe operation requires operator reconciliation after idempotency expiry")
var ErrWorkspaceSubscriptionExists = errors.New("workspace already has a subscription")
var ErrCheckoutSessionExpired = errors.New("checkout session expired")

type WorkspaceProduct struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	CatalogType   string `json:"catalog_type"`
	UnitAmount    *int64 `json:"unit_amount"`
	Currency      string `json:"currency"`
	Interval      string `json:"interval"`
	PriceVerified bool   `json:"price_verified"`
	Version       int64  `json:"version"`
	UnitBytes     *int64 `json:"unit_bytes"`
	MaxQuantity   *int   `json:"max_quantity"`
	// Plan is what a subscription gives, for the page that sells it; only Products fills it.
	Plan *PlanFacts `json:"plan,omitempty"`
}

// PlanFacts is what a plan includes now.
type PlanFacts struct {
	// AllowanceBytes is the traffic included each month, per seat for a team.
	AllowanceBytes int64 `json:"allowance_bytes"`
	// RelayMbit is the relay speed, ThrottleMbit the speed once the included traffic is used up.
	RelayMbit    float64 `json:"relay_mbit"`
	ThrottleMbit float64 `json:"throttle_mbit"`
	// Limits holds each count limit, nil where the plan has none; raw_tunnels is per seat for a team.
	Limits map[planlimits.Kind]*int `json:"limits"`
}

func planFacts(plan limits.Plan, counts map[planlimits.Kind]*int) *PlanFacts {
	set := limits.ForPlan(plan)
	return &PlanFacts{AllowanceBytes: set.TrafficBytes, RelayMbit: set.RelayMbit, ThrottleMbit: set.SlowMbit, Limits: counts}
}

type PortalConfigurations struct{ Personal, Team string }

func NewWorkspaceService(store *db.DB, stripe StripeClient, key string, portals ...PortalConfigurations) *WorkspaceService {
	s := &WorkspaceService{store: store, stripe: stripe, key: key, topupMaxQuantity: config.Default().Billing.TopupMaxQuantity}
	for _, configuration := range portals {
		s.portals = configuration
	}
	return s
}

const staleProviderReadWindow = 5 * time.Minute

func (s *WorkspaceService) Overview(ctx context.Context, account, team string) (Workspace, error) {
	var out Workspace
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		out, err = WorkspaceTx(ctx, tx, account, team, false)
		if err != nil {
			return err
		}
		if out.ProductCode != "" {
			p, priceErr := workspaceProduct(tx.QueryRow(ctx, `SELECT code,catalog_ref,verified_unit_amount,verified_currency,verified_interval,version,catalog_type FROM billing_products WHERE code=$1 AND provider='stripe'`, out.ProductCode))
			if priceErr != nil && priceErr != pgx.ErrNoRows {
				return priceErr
			}
			if priceErr == nil {
				out.Product = &p
			}
		}
		out.Topups, out.TopupBytesPurchased, out.TopupBytesRemaining, err = WorkspaceTopupsTx(ctx, tx, out.ID, time.Now().UTC())
		if err != nil {
			return err
		}
		overview, err := planlimits.OverviewTx(ctx, tx, planlimits.Scope{Account: account, Team: team})
		if err != nil {
			return err
		}
		out.Limits, out.BrowserSignInRequired, out.SeatsGranted, out.SSOAddon, out.SCIMAddon = overview.Usage, overview.Gated, overview.Seats, overview.SSO, overview.SCIM
		addProductLimits(&out, team != "")
		return s.usageOverviewTx(ctx, tx, &out)
	})
	return out, err
}

type WorkspaceProductPage struct {
	Items []WorkspaceProduct `json:"items"`
	Total int                `json:"-"`
}

func workspaceProduct(row interface{ Scan(...any) error }) (WorkspaceProduct, error) {
	var p WorkspaceProduct
	var metadata string
	var amount sql.NullInt64
	var currency, interval sql.NullString
	if err := row.Scan(&p.Code, &metadata, &amount, &currency, &interval, &p.Version, &p.CatalogType); err != nil {
		return p, err
	}
	var product Product
	if err := parseProductMetadata(metadata, &product); err != nil {
		return p, err
	}
	p.UnitBytes = product.BytesAmount
	p.Name = product.DisplayName
	if p.Name == "" {
		p.Name = p.Code
	}
	p.PriceVerified = amount.Valid && currency.Valid && interval.Valid
	if p.PriceVerified {
		p.UnitAmount = &amount.Int64
		p.Currency = currency.String
		p.Interval = interval.String
	}
	return p, nil
}

func (s *WorkspaceService) Products(ctx context.Context, account, team string, limit, offset int) (WorkspaceProductPage, error) {
	out := WorkspaceProductPage{Items: []WorkspaceProduct{}}
	if limit < 1 || limit > 200 || offset < 0 {
		return out, ErrInvalidProductPage
	}
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = WorkspaceProductPage{Items: []WorkspaceProduct{}}
		w, err := WorkspaceTx(ctx, tx, account, team, false)
		if err != nil {
			return err
		}
		// A personal workspace also sees what a team costs and gives; Checkout still sells a team plan only to a team.
		catalog, also := "personal_subscription", "team_subscription"
		if w.TeamID != "" {
			catalog, also = "team_subscription", AddonCatalog
		}
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM billing_products WHERE provider='stripe' AND active AND (catalog_type=$1 OR catalog_type='top_up' OR catalog_type=$2)`, catalog, also).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT code,catalog_ref,verified_unit_amount,verified_currency,verified_interval,version,catalog_type FROM billing_products WHERE provider='stripe' AND active AND (catalog_type=$1 OR catalog_type='top_up' OR catalog_type=$4) ORDER BY code LIMIT $2 OFFSET $3`, catalog, limit, offset, also)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := workspaceProduct(rows)
			if err != nil {
				return err
			}
			switch p.CatalogType {
			case "top_up":
				p.MaxQuantity = &s.topupMaxQuantity
			case "personal_subscription":
				p.Plan = planFacts(limits.Pro, planlimits.Advertised(planlimits.Scope{Account: account}, p.Code))
			case "team_subscription":
				p.Plan = planFacts(limits.Team, planlimits.Advertised(planlimits.Scope{Account: account, Team: "any"}, p.Code))
			}
			out.Items = append(out.Items, p)
		}
		return rows.Err()
	})
	return out, err
}

type workspaceOperation struct {
	WorkspaceID, Actor, Kind, Hash, State string
	Ciphertext, RequestCiphertext         []byte
	ProviderAttemptedAt                   sql.NullTime
	UpdatedAt                             time.Time
}

type checkoutProviderRequest struct {
	CustomerID, PriceID, PredecessorSubscriptionID string
	Quantity                                       int
	SuccessURL, CancelURL                          string
}

func workspaceRequestHash(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

func (s *WorkspaceService) Checkout(ctx context.Context, account, email, team, productCode, key, successURL, cancelURL string, productVersion int64) (CheckoutSession, error) {
	if s.stripe == nil {
		return CheckoutSession{}, ErrStripeUnavailable
	}
	if s.key == "" {
		return CheckoutSession{}, ErrWorkspaceEncryptionUnavailable
	}
	requestHash, err := workspaceRequestHash(struct {
		Actor, Email, Team, Product, Success, Cancel string
		ProductVersion                               int64
	}{account, email, team, productCode, successURL, cancelURL, productVersion})
	if err != nil {
		return CheckoutSession{}, err
	}
	// The newest checkout's Stripe state is read before the transaction: WorkspaceTx holds the team write
	// lock, and no provider call runs under a database lock (F21-20). The transaction uses it only if that
	// checkout is still the newest.
	priorState, err := s.priorCheckoutState(ctx, account, team, key)
	if err != nil {
		return CheckoutSession{}, err
	}
	var workspace Workspace
	var priceID string
	var replay *CheckoutSession
	var providerRequest checkoutProviderRequest
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		workspace, err = WorkspaceTx(ctx, tx, account, team, true)
		if err != nil {
			return err
		}
		expected := "personal_subscription"
		if workspace.TeamID != "" {
			expected = "team_subscription"
		}
		var catalog string
		var currentVersion int64
		if err = tx.QueryRow(ctx, `SELECT provider_price_id,catalog_type,version FROM billing_products WHERE code=$1 AND provider='stripe' AND active`, productCode).Scan(&priceID, &catalog, &currentVersion); err != nil {
			if err == pgx.ErrNoRows {
				return ErrUnknownProduct
			}
			return err
		}
		if currentVersion != productVersion {
			return ErrProductChanged
		}
		if catalog != expected {
			return ErrUnknownProduct
		}
		quantity := 1
		if workspace.TeamID != "" {
			quantity = workspace.Members
		}
		providerRequest = checkoutProviderRequest{CustomerID: workspace.CustomerID, PriceID: priceID, PredecessorSubscriptionID: workspace.SubscriptionID, Quantity: quantity, SuccessURL: successURL, CancelURL: cancelURL}
		op, found, err := loadWorkspaceOperation(ctx, tx, key)
		if err != nil {
			return err
		}
		if found {
			if op.WorkspaceID != workspace.ID || op.Actor != account || op.Kind != "checkout" || op.Hash != requestHash {
				return ErrIdempotencyConflict
			}
			switch op.State {
			case "succeeded":
				var v CheckoutSession
				if err := s.decryptResult(op.Ciphertext, &v); err != nil {
					return err
				}
				replay = &v
				return nil
			case "uncertain":
				if op.ProviderAttemptedAt.Valid && time.Since(op.ProviderAttemptedAt.Time) >= 24*time.Hour {
					return ErrStripeOperationExpired
				}
				if err = s.decryptResult(op.RequestCiphertext, &providerRequest); err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `UPDATE billing_workspace_operations SET state='pending',updated_at=now() WHERE idempotency_key=$1 AND state='uncertain'`, key)
				return err
			case "failed":
				return ErrWorkspaceOperationFailed
			default:
				if time.Since(op.UpdatedAt) < time.Minute {
					return ErrCheckoutPending
				}
				if op.ProviderAttemptedAt.Valid && time.Since(op.ProviderAttemptedAt.Time) >= 24*time.Hour {
					return ErrStripeOperationExpired
				}
				if err = s.decryptResult(op.RequestCiphertext, &providerRequest); err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `UPDATE billing_workspace_operations SET updated_at=now() WHERE idempotency_key=$1`, key)
				return err
			}
		}
		if workspace.SubscriptionID != "" && workspace.State != "canceled" && workspace.State != "incomplete_expired" {
			return ErrWorkspaceSubscriptionExists
		}
		// An abandoned checkout can also belong to a replacement of a canceled
		// subscription. Only ignore receipts predating that subscription state.
		// Checkout operations are serialized per workspace. If the newest
		// successful receipt has another predecessor, an older receipt cannot be
		// the outstanding checkout for the current subscription.
		var priorKey string
		var priorCipher, requestCipher []byte
		e := tx.QueryRow(ctx, `SELECT idempotency_key,result_ciphertext,request_ciphertext FROM billing_workspace_operations WHERE workspace_id=$1 AND kind='checkout' AND state='succeeded' ORDER BY updated_at DESC LIMIT 1`, workspace.ID).Scan(&priorKey, &priorCipher, &requestCipher)
		if e == nil {
			var request checkoutProviderRequest
			if e = s.decryptResult(requestCipher, &request); e != nil {
				return e
			}
			if request.PredecessorSubscriptionID == workspace.SubscriptionID {
				var prior CheckoutSession
				if e = s.decryptResult(priorCipher, &prior); e != nil {
					return e
				}
				if priorState.key != priorKey {
					// Another checkout finished since the read before the lock; the caller retries.
					return ErrCheckoutPending
				}
				if priorState.err != nil {
					return priorState.err
				}
				state := priorState.session
				if state.ID != prior.ProviderSessionID || state.CustomerID != prior.ProviderCustomerID || state.CheckoutOperation != priorKey {
					return ErrProviderOutcomeUnknown
				}
				if state.Status != "expired" {
					return ErrCheckoutPending
				}
			}
		} else if e != pgx.ErrNoRows {
			return e
		}
		b, e := json.Marshal(providerRequest)
		if e != nil {
			return e
		}
		cipher, e := secrets.Encrypt(s.key, string(b))
		if e != nil {
			return e
		}
		err = insertPendingOperationTx(ctx, tx, key, workspace.ID, account, "checkout", requestHash, cipher)
		return err
	})
	if err != nil {
		return CheckoutSession{}, err
	}
	if replay != nil {
		state, e := s.stripe.GetCheckoutSession(ctx, replay.ProviderSessionID)
		if e != nil {
			return CheckoutSession{}, e
		}
		if state.ID != replay.ProviderSessionID || state.CustomerID != replay.ProviderCustomerID || state.CheckoutOperation != key {
			return CheckoutSession{}, ErrProviderOutcomeUnknown
		}
		switch state.Status {
		case "open":
			if err := s.reauthorizeBilling(ctx, account, team); err != nil {
				return CheckoutSession{}, err
			}
			if state.URL != "" {
				replay.URL = state.URL
			}
			return *replay, nil
		case "expired":
			return CheckoutSession{}, ErrCheckoutSessionExpired
		default:
			return CheckoutSession{}, ErrCheckoutPending
		}
	}

	if providerRequest.CustomerID == "" {
		if _, err = s.store.SQL().ExecContext(ctx, `UPDATE paperboat.billing_workspace_operations SET provider_attempted_at=COALESCE(provider_attempted_at,now()) WHERE idempotency_key=$1 AND state='pending'`, key); err != nil {
			return CheckoutSession{}, err
		}
		customerID, callErr := s.stripe.CreateCustomer(ctx, workspace.ID, email, key+":customer")
		if callErr != nil {
			return CheckoutSession{}, s.failOperation(ctx, key, callErr)
		}
		err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			w, e := WorkspaceTx(ctx, tx, account, team, true)
			if e != nil {
				return e
			}
			if w.CustomerID != "" && w.CustomerID != customerID {
				return errors.New("workspace already has a different provider customer")
			}
			_, e = tx.Exec(ctx, `UPDATE billing_workspaces SET provider_customer_id=$2,updated_at=now(),revision=revision+1 WHERE id=$1`, w.ID, customerID)
			return e
		})
		if err != nil {
			_ = s.markOperation(ctx, key, "uncertain")
			return CheckoutSession{}, errors.Join(ErrProviderOutcomeUnknown, err)
		}
		workspace.CustomerID = customerID
		providerRequest.CustomerID = customerID
		b, _ := json.Marshal(providerRequest)
		cipher, e := secrets.Encrypt(s.key, string(b))
		if e != nil {
			return CheckoutSession{}, e
		}
		if _, e = s.store.SQL().ExecContext(ctx, `UPDATE paperboat.billing_workspace_operations SET request_ciphertext=$2,updated_at=now() WHERE idempotency_key=$1 AND state='pending'`, key, cipher); e != nil {
			return CheckoutSession{}, e
		}
	}
	if providerRequest.Quantity < 1 {
		_ = s.markOperation(ctx, key, "failed")
		return CheckoutSession{}, errors.New("workspace has no billable members")
	}
	_, err = s.store.SQL().ExecContext(ctx, `UPDATE paperboat.billing_workspace_operations SET provider_attempted_at=COALESCE(provider_attempted_at,now()) WHERE idempotency_key=$1 AND state='pending'`, key)
	if err != nil {
		return CheckoutSession{}, err
	}
	session, err := s.stripe.CreateSubscriptionCheckout(ctx, StripeCheckoutInput{CustomerID: providerRequest.CustomerID, PriceID: providerRequest.PriceID, Quantity: providerRequest.Quantity, SuccessURL: providerRequest.SuccessURL, CancelURL: providerRequest.CancelURL, IdempotencyKey: key})
	if err != nil {
		return CheckoutSession{}, s.failOperation(ctx, key, err)
	}
	if err = s.completeOperation(ctx, key, session); err != nil {
		_ = s.markOperation(ctx, key, "uncertain")
		return CheckoutSession{}, errors.Join(ErrProviderOutcomeUnknown, err)
	}
	if err := s.reauthorizeBilling(ctx, account, team); err != nil {
		return CheckoutSession{}, err
	}
	return session, nil
}

func (s *WorkspaceService) reauthorizeBilling(ctx context.Context, account, team string) error {
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := WorkspaceTx(ctx, tx, account, team, true)
		return err
	})
}

func loadWorkspaceOperation(ctx context.Context, tx *db.Tx, key string) (workspaceOperation, bool, error) {
	var o workspaceOperation
	err := tx.QueryRow(ctx, `SELECT workspace_id,actor_user_id,kind,request_hash,state,result_ciphertext,request_ciphertext,provider_attempted_at,updated_at FROM billing_workspace_operations WHERE idempotency_key=$1`, key).Scan(&o.WorkspaceID, &o.Actor, &o.Kind, &o.Hash, &o.State, &o.Ciphertext, &o.RequestCiphertext, &o.ProviderAttemptedAt, &o.UpdatedAt)
	if err == pgx.ErrNoRows {
		return o, false, nil
	}
	return o, err == nil, err
}

func (s *WorkspaceService) decryptResult(cipher []byte, out any) error {
	plain, err := secrets.Decrypt(s.key, cipher)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(plain), out)
}
func (s *WorkspaceService) encryptResult(value any) ([]byte, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return secrets.Encrypt(s.key, string(b))
}
func (s *WorkspaceService) completeOperation(ctx context.Context, key string, result any) error {
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	cipher, err := secrets.Encrypt(s.key, string(b))
	if err != nil {
		return err
	}
	tag, err := s.store.SQL().ExecContext(ctx, `UPDATE paperboat.billing_workspace_operations SET state='succeeded',result_ciphertext=$2,updated_at=now() WHERE idempotency_key=$1 AND state='pending'`, key, cipher)
	if err != nil {
		return err
	}
	n, _ := tag.RowsAffected()
	if n != 1 {
		return errors.New("billing operation completion lost")
	}
	return nil
}
func (s *WorkspaceService) markOperation(ctx context.Context, key, state string) error {
	_, err := s.store.SQL().ExecContext(ctx, `UPDATE paperboat.billing_workspace_operations SET state=$2,updated_at=now() WHERE idempotency_key=$1 AND state='pending'`, key, state)
	return err
}
func stripeOutcomeUncertain(err error) bool {
	var api StripeAPIError
	return errors.Is(err, ErrProviderOutcomeUnknown) || !errors.As(err, &api) || api.StatusCode == http.StatusConflict || api.StatusCode == http.StatusTooManyRequests || api.StatusCode >= http.StatusInternalServerError
}
func (s *WorkspaceService) failOperation(ctx context.Context, key string, providerErr error) error {
	if stripeOutcomeUncertain(providerErr) {
		_ = s.markOperation(ctx, key, "uncertain")
		return errors.Join(ErrProviderOutcomeUnknown, providerErr)
	}
	_ = s.markOperation(ctx, key, "failed")
	return providerErr
}

func (s *WorkspaceService) HandleWebhook(ctx context.Context, event StripeWebhook) (bool, error) {
	if s.stripe == nil {
		return false, ErrStripeUnavailable
	}
	if event.ID == "" {
		return false, nil
	}
	var already bool
	if err := s.store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.stripe_events WHERE id=$1)`, event.ID).Scan(&already); err != nil {
		return false, err
	}
	if already {
		return false, nil
	}
	if handled, processed, err := s.handleTeamCreationWebhook(ctx, event); handled || err != nil {
		return processed, err
	}
	if handled, processed, err := s.handleTopupWebhook(ctx, event); handled {
		return processed, err
	}
	subscriptionID := event.SubscriptionID()
	if subscriptionID == "" {
		return false, nil
	}
	return s.reconcileSubscription(ctx, subscriptionID, &event)
}

// reconcileSubscription applies an authoritative Stripe snapshot. Webhooks and
// operator recovery share this path so neither can manufacture subscription state.
func (s *WorkspaceService) reconcileSubscription(ctx context.Context, subscriptionID string, event *StripeWebhook) (bool, error) {
	return s.reconcileSubscriptionWith(ctx, StripeSubscription{ID: subscriptionID}, event)
}

// reconcileSubscriptionWith applies known, a snapshot the caller just got from Stripe's answer to its own change, instead of
// reading one that may still predate the change; a known with only an ID is read from Stripe.
func (s *WorkspaceService) reconcileSubscriptionWith(ctx context.Context, known StripeSubscription, event *StripeWebhook) (bool, error) {
	subscriptionID := known.ID
	// One reconcile per subscription at a time in this process: the Stripe read happens before any
	// database lock (F21-20), and the snapshot applied is the one read after the previous reconcile.
	gate := &subscriptionReconcileGates[subscriptionGate(subscriptionID)]
	gate.Lock()
	defer gate.Unlock()
	initial, err := known, error(nil)
	if known.CustomerID == "" {
		initial, err = s.stripe.GetSubscription(ctx, subscriptionID)
	}
	if err != nil {
		return false, err
	}
	initial, dropReduction, err := s.reapplySeatReductionOnResume(ctx, initial)
	if err != nil {
		return false, err
	}
	processed, openPaidWindow, openPaidInvoice := false, "", ""
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var workspaceID string
		err := tx.QueryRow(ctx, `SELECT id FROM billing_workspaces WHERE provider_customer_id=$1 OR provider_subscription_id=$2 FOR UPDATE`, initial.CustomerID, subscriptionID).Scan(&workspaceID)
		// The customer id is stored before any checkout opens, so no workspace means a subscription that is not ours
		// (or whose workspace is gone): record and acknowledge the event, or Stripe retries it for days.
		if errors.Is(err, pgx.ErrNoRows) && event != nil {
			slog.WarnContext(ctx, "billing: stripe event for a subscription no workspace owns; acknowledged without changes",
				"event_id", event.ID, "event_type", event.Type, "subscription_id", subscriptionID, "customer_id", initial.CustomerID)
			if _, err = tx.Exec(ctx, `INSERT INTO stripe_events(id,event_type,subscription_id) VALUES($1,$2,$3) ON CONFLICT (id) DO NOTHING`, event.ID, event.Type, subscriptionID); err != nil {
				return err
			}
			processed = true
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, workspaceID); err != nil {
			return err
		}
		var exists bool
		if event != nil {
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stripe_events WHERE id=$1)`, event.ID).Scan(&exists); err != nil || exists {
				return err
			}
		}
		current := initial
		if current.CustomerID != initial.CustomerID || current.ID != subscriptionID {
			return errors.New("stripe subscription identity changed during reconciliation")
		}
		// Stripe can serve the subscription from before a change it just
		// announced. Do not acknowledge that event: the provider retries it and the
		// next read reflects the cancellation.
		if event != nil {
			if cancelling, known := event.ReportsCancellation(); known && cancelling != current.CancelAtPeriodEnd &&
				time.Since(time.Unix(event.Created, 0)) < staleProviderReadWindow {
				return ErrProviderOutcomeUnknown
			}
		}
		var team sql.NullString
		var existingSubscription sql.NullString
		var existingState string
		var grantRunning, grantMarked bool
		if err = tx.QueryRow(ctx, `SELECT team_id,provider_subscription_id,state,coalesce(grant_until>now(),false),grant_until IS NOT NULL FROM billing_workspaces WHERE id=$1`, workspaceID).Scan(&team, &existingSubscription, &existingState, &grantRunning, &grantMarked); err != nil {
			return err
		}
		// A support grant owns the plan while it runs. The snapshot is read live (never the event payload), so a replayed
		// or late event for an old subscription carries that subscription's current state, cancelled, and must not
		// replace the grant; only a subscription that is really paid for does (and then ends the grant).
		if grantRunning && current.Status != "active" {
			if event != nil {
				if _, err = tx.Exec(ctx, `INSERT INTO stripe_events(id,event_type,subscription_id) VALUES($1,$2,$3)`, event.ID, event.Type, current.ID); err != nil {
					return err
				}
			}
			processed = true
			return nil
		}
		newSubscription := !existingSubscription.Valid || existingSubscription.String != current.ID
		if newSubscription {
			allowed := current.CheckoutOperation != ""
			if existingSubscription.Valid {
				allowed = allowed && (existingState == "canceled" || existingState == "incomplete_expired")
			}
			if allowed {
				op, found, loadErr := loadWorkspaceOperation(ctx, tx, current.CheckoutOperation)
				if loadErr != nil {
					return loadErr
				}
				// Stripe can publish the subscription before the checkout caller has
				// durably recorded its successful result. Do not acknowledge and
				// deduplicate that event: a provider retry must be able to reconcile it
				// after checkout recovery completes the matching operation.
				if found && op.WorkspaceID == workspaceID && op.Kind == "checkout" &&
					(op.State == "pending" || op.State == "uncertain") {
					return ErrProviderOutcomeUnknown
				}
				allowed = found && op.WorkspaceID == workspaceID && op.Kind == "checkout" && op.State == "succeeded"
				if allowed {
					var request checkoutProviderRequest
					if err = s.decryptResult(op.RequestCiphertext, &request); err != nil {
						return err
					}
					predecessor := ""
					if existingSubscription.Valid {
						predecessor = existingSubscription.String
					}
					// A grant cleared the lapsed subscription's id, so a checkout started before it names a predecessor
					// the row no longer holds; our own succeeded checkout of this workspace is proof enough then.
					allowed = request.PredecessorSubscriptionID == predecessor || (grantMarked && !existingSubscription.Valid)
				}
			}
			if !allowed {
				if event != nil {
					if _, err = tx.Exec(ctx, `INSERT INTO stripe_events(id,event_type,subscription_id) VALUES($1,$2,$3)`, event.ID, event.Type, current.ID); err != nil {
						return err
					}
				}
				processed = true
				return nil
			}
		}
		var productCode, catalog string
		if err = tx.QueryRow(ctx, `SELECT p.code,p.catalog_type FROM billing_workspaces w JOIN billing_products p ON p.provider='stripe' AND p.provider_price_id=$2 WHERE w.id=$1`, workspaceID, current.PriceID).Scan(&productCode, &catalog); err != nil {
			// An unmapped price is a catalog bug, never acknowledged: dropping it would lose a paid plan. Stripe retries.
			if errors.Is(err, pgx.ErrNoRows) {
				slog.ErrorContext(ctx, "billing: stripe subscription price is not in the product catalog; event not acknowledged",
					"workspace_id", workspaceID, "subscription_id", current.ID, "price_id", current.PriceID)
			}
			return err
		}
		expected := "personal_subscription"
		if team.Valid {
			expected = "team_subscription"
		}
		if catalog != expected {
			return errors.New("stripe product does not match workspace scope")
		}
		var previousProduct, previousState, previousExpiredInvoice string
		var previousGraceInvoice sql.NullString
		var wasCancelling, previousGraceEnded bool
		if err = tx.QueryRow(ctx, `SELECT coalesce(product_code,''),state,cancel_at_period_end,renewal_grace_invoice_id,renewal_grace_expired_invoice_id,coalesce(renewal_grace_until<=now(),false) FROM billing_workspaces WHERE id=$1`, workspaceID).Scan(&previousProduct, &previousState, &wasCancelling, &previousGraceInvoice, &previousExpiredInvoice, &previousGraceEnded); err != nil {
			return err
		}
		if err = updateRenewalGraceTx(ctx, tx, workspaceID, current, event); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE billing_workspaces SET provider_subscription_id=$2,provider_item_id=$3,product_code=$4,state=$5,quantity=$6,period_start=$7,period_end=$8,cancel_at_period_end=$9,bandwidth_anchor=CASE WHEN $5='active' THEN coalesce(bandwidth_anchor,$7) ELSE bandwidth_anchor END,grant_until=NULL,updated_at=now(),revision=revision+1 WHERE id=$1 AND provider_customer_id=$10`, workspaceID, current.ID, current.ItemID, productCode, current.Status, current.Quantity, current.PeriodStart, current.PeriodEnd, current.CancelAtPeriodEnd, current.CustomerID); err != nil {
			return err
		}
		// A plan or state change is a product event (retention, revenue): record it so analytics and support can see it.
		first := !existingSubscription.Valid
		if productCode != previousProduct || current.Status != previousState || first {
			if err = audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "plan.changed", ResourceType: "billing_workspace", ResourceID: workspaceID,
				Metadata: map[string]any{"product_code": productCode, "state": current.Status, "previous_product_code": previousProduct, "previous_state": previousState, "first_subscription": first}}); err != nil {
				return err
			}
		}
		if current.Status == "active" || current.Status == "trialing" {
			openPaidWindow = workspaceID
			if event != nil && event.Data.Object.Object == "invoice" {
				openPaidInvoice = event.Data.Object.ID
			}
		}
		if team.Valid {
			if err = syncAddonTx(ctx, tx, workspaceID, current, newSubscription); err != nil {
				return err
			}
		}
		if (current.Status == "past_due" || current.Status == "unpaid") && current.RenewalInvoiceID != "" {
			var deadline sql.NullTime
			var inGrace bool
			if err = tx.QueryRow(ctx, `SELECT renewal_grace_until,coalesce(renewal_grace_until>now(),false) AND renewal_grace_expired_invoice_id='' FROM billing_workspaces WHERE id=$1`, workspaceID).Scan(&deadline, &inGrace); err != nil {
				return err
			}
			if inGrace {
				if err = tryNoticeTx(ctx, tx, workspaceID, "renewal_failed", func(ctx context.Context, tx *db.Tx) error {
					return s.noticeRenewalFailureTx(ctx, tx, workspaceID, current.RenewalInvoiceID, deadline)
				}); err != nil {
					return err
				}
			}
		}
		if current.Status == "active" && !newSubscription && previousGraceInvoice.Valid &&
			(previousState == "past_due" || previousState == "unpaid") {
			wasPaused := previousExpiredInvoice != "" || previousGraceEnded
			if err = tryNoticeTx(ctx, tx, workspaceID, "renewal_paid", func(ctx context.Context, tx *db.Tx) error {
				return s.noticeRenewalPaidTx(ctx, tx, workspaceID, previousGraceInvoice.String, wasPaused)
			}); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE billing_workspaces SET scheduled_quantity=NULL,scheduled_quantity_at=NULL WHERE id=$1 AND (scheduled_quantity_at<=$2 OR scheduled_quantity>=quantity OR (team_id IS NULL AND $3))`, workspaceID, current.PeriodStart, current.CancelAtPeriodEnd); err != nil {
			return err
		}
		// A reduction whose date has come (applied or not), one that reduces nothing, or a personal plan's on
		// cancel, is over.
		// A scheduled seat reduction is kept while the subscription is cancelling: Stripe releases the schedule
		// on cancel, and if the customer keeps the plan reapplySeatReductionOnResume schedules it again (L37).
		// It is dropped once it can no longer apply: the subscription ended or was replaced, or the cancel was
		// lifted without the reduction being scheduled again (Stripe refused it, or the team uses more seats).
		if newSubscription || current.Status == "canceled" || current.Status == "incomplete_expired" ||
			(!current.CancelAtPeriodEnd && current.ScheduleID == "" && (wasCancelling || dropReduction)) {
			if _, err = tx.Exec(ctx, `UPDATE billing_workspaces SET scheduled_quantity=NULL,scheduled_quantity_at=NULL WHERE id=$1`, workspaceID); err != nil {
				return err
			}
		}
		if event != nil {
			if _, err = tx.Exec(ctx, `INSERT INTO stripe_events(id,event_type,subscription_id) VALUES($1,$2,$3)`, event.ID, event.Type, current.ID); err != nil {
				return err
			}
		}
		processed = true
		return nil
	})
	// A payment that restores the paid plan (after a lapsed grace, B2) opens the paid allowance window now: the
	// relay and edge gates read the usage rows only, so a Free row left open would keep the account at the Free
	// allowance and relay speed until it ended. It runs on every paid snapshot, not only a state change (the row
	// may already say active), in its own transaction after the subscription state committed: usage-row trouble
	// never blocks a paid webhook, and the next bandwidth check of the workspace retries it.
	if err == nil && processed && openPaidWindow != "" {
		if checkErr := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, checkErr := s.CheckWorkspaceBandwidthTx(ctx, tx, openPaidWindow, time.Now())
			return checkErr
		}); checkErr != nil {
			// A paying workspace stays at the Free allowance until a later check opens the window: ours to fix, once
			// per streak of that workspace.
			supportreport.CaptureStreak(ctx, &paidWindowFailures, openPaidWindow, "http_billing", "reconciliation", "billing_operation_failed", checkErr)
			slog.WarnContext(ctx, "billing: paid allowance window not opened after the payment; the next bandwidth check retries it",
				"workspace_id", openPaidWindow, "subscription_id", subscriptionID, "invoice_id", openPaidInvoice, "error_type", fmt.Sprintf("%T", checkErr), "error", checkErr.Error())
		} else {
			supportreport.EndStreak(ctx, &paidWindowFailures, openPaidWindow, "http_billing")
		}
	}
	return processed, err
}

// checkoutProviderState is the provider's view of a workspace's newest successful checkout, read with no
// database lock held.
type checkoutProviderState struct {
	key     string
	session StripeCheckoutState
	err     error
}

func (s *WorkspaceService) priorCheckoutState(ctx context.Context, account, team, key string) (checkoutProviderState, error) {
	workspaceID := "personal:" + account
	if team != "" {
		workspaceID = "team:" + team
	}
	var out checkoutProviderState
	var priorCipher []byte
	err := s.store.SQL().QueryRowContext(ctx, `SELECT idempotency_key,result_ciphertext FROM paperboat.billing_workspace_operations WHERE workspace_id=$1 AND kind='checkout' AND state='succeeded' ORDER BY updated_at DESC LIMIT 1`, workspaceID).Scan(&out.key, &priorCipher)
	if errors.Is(err, sql.ErrNoRows) {
		return checkoutProviderState{}, nil
	}
	if err != nil {
		return checkoutProviderState{}, err
	}
	var prior CheckoutSession
	if err = s.decryptResult(priorCipher, &prior); err != nil {
		return checkoutProviderState{}, err
	}
	out.session, out.err = s.stripe.GetCheckoutSession(ctx, prior.ProviderSessionID)
	// An abandoned checkout (L38) stays open on Stripe for a day and would block every new checkout of the
	// workspace. Expire our own recorded session first (never on a retry of that same checkout, which replays it); if it completed meanwhile Stripe refuses, and the
	// re-read reports the completion, which still blocks a second subscription.
	if expirer, ok := s.stripe.(checkoutSessionExpirer); ok && out.key != key && out.err == nil && out.session.Status == "open" &&
		out.session.ID == prior.ProviderSessionID && out.session.CustomerID == prior.ProviderCustomerID && out.session.CheckoutOperation == out.key {
		// Only a caller allowed to manage this workspace's billing may end its checkout.
		if err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, e := WorkspaceTx(ctx, tx, account, team, true)
			return e
		}); err != nil {
			return checkoutProviderState{}, err
		}
		_ = expirer.ExpireCheckoutSession(ctx, prior.ProviderSessionID)
		out.session, out.err = s.stripe.GetCheckoutSession(ctx, prior.ProviderSessionID)
	}
	return out, nil
}

// checkoutSessionExpirer ends an open Stripe Checkout session so it can no longer be paid.
type checkoutSessionExpirer interface {
	ExpireCheckoutSession(ctx context.Context, id string) error
}

// subscriptionReconcileGates serialize reconciles of one subscription in this process (bounded: a
// subscription hashes onto one of them).
var subscriptionReconcileGates [64]sync.Mutex

func subscriptionGate(subscriptionID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(subscriptionID))
	return int(h.Sum32() % uint32(len(subscriptionReconcileGates)))
}

// addProductLimits adds package limits' product caps to the overview's limits. Team members,
// invitations and seats exist only on a team workspace (free and pro have no teams), so a personal
// workspace's overview omits them.
func addProductLimits(out *Workspace, isTeam bool) {
	if out.Limits == nil {
		out.Limits = map[planlimits.Kind]planlimits.Usage{}
	}
	ptr := func(v int) *int { return &v }
	l := limits.ForPlan(limits.Free)
	if isTeam {
		l = limits.Teams()
		used := out.SeatsUsed
		out.Limits[planlimits.TeamMembers] = planlimits.Usage{Used: out.Members, Limit: ptr(l.TeamMembers)}
		out.Limits[planlimits.Invitations] = planlimits.Usage{Used: max(used-out.Members, 0), Limit: ptr(l.Invitations)}
		out.Limits[planlimits.Seats] = planlimits.Usage{Used: used, Min: ptr(l.Seats.Min), Limit: ptr(l.Seats.Max)}
	}
	out.Limits[planlimits.TeamsPerAccount] = planlimits.Usage{Limit: ptr(l.TeamsPerAccount)}
	out.Limits[planlimits.PendingInvites] = planlimits.Usage{Limit: ptr(l.PendingInvites)}
	out.Limits[planlimits.VaultMembers] = planlimits.Usage{Limit: ptr(l.VaultMembers)}
	out.Limits[planlimits.ActiveCredentials] = planlimits.Usage{Limit: ptr(l.ActiveCredentials)}
	out.Limits[planlimits.VaultRotate] = planlimits.Usage{Limit: ptr(l.VaultRotate)}
}

// paidWindowFailures holds, per workspace, the streak of paid allowance windows not opened after a payment.
var paidWindowFailures reporting.Streaks
