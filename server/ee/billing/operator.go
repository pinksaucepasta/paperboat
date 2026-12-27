package billing

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/shared/paging"

	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
)

// The operator API answers these as it answers its other operator actions.
var (
	ErrOperatorBillingForbidden = fmt.Errorf("operator billing permission denied: %w", operatoractions.ErrForbidden)
	ErrOperatorBillingInvalid   = fmt.Errorf("operator billing input is invalid: %w", operatoractions.ErrInvalid)
	ErrOperatorBillingConflict  = fmt.Errorf("operator billing version or idempotency conflict: %w", operatoractions.ErrConflict)
	ErrOperatorBillingNotFound  = fmt.Errorf("operator billing target not found: %w", operatoractions.ErrNotFound)
)

var billingCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,63}$`)
var stripeCurrencyPattern = regexp.MustCompile(`^[a-z]{3}$`)

type StripePrice struct {
	ID, ProductID, Currency, Interval string
	UnitAmount                        int64
	Active, Recurring, Licensed       bool
}

func (c HTTPStripeClient) GetPrice(ctx context.Context, id string) (StripePrice, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return StripePrice{}, ErrOperatorBillingInvalid
	}
	var out stripePriceResponse
	requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.do(requestCtx, http.MethodGet, "/v1/prices/"+url.PathEscape(id), "", nil, &out); err != nil {
		return StripePrice{}, err
	}
	if out.ID != id {
		return StripePrice{}, errors.New("stripe answered with another price")
	}
	return out.price()
}

type Product struct {
	Code              string `json:"code"`
	DisplayName       string `json:"display_name"`
	CatalogType       string `json:"catalog_type"`
	ProviderPriceID   string `json:"price_id"`
	ProviderProductID string `json:"product_id"`
	UnitAmount        int64  `json:"unit_amount"`
	PriceVerified     bool   `json:"price_verified"`
	Currency          string `json:"currency"`
	Interval          string `json:"interval"`
	BytesAmount       *int64 `json:"bytes_amount"`
	Active            bool   `json:"active"`
	Version           int64  `json:"version"`
}

type ProductPage = paging.Page[Product]

type OperatorService struct {
	store     *db.DB
	catalogue *CatalogueService // nil without Stripe
	audit     *audit.Writer
}

func NewOperatorService(store *db.DB, catalogue *CatalogueService) *OperatorService {
	return &OperatorService{store: store, catalogue: catalogue, audit: audit.NewWriter(store)}
}

func (s *OperatorService) ListProducts(ctx context.Context, actorID, after string, limit int) (ProductPage, error) {
	cursors := paging.List{Name: "admin-products"}
	after, cursorErr := cursors.Key(after)
	if cursorErr != nil || len(after) > 128 || (after != "" && !billingCodePattern.MatchString(after)) {
		return ProductPage{}, ErrOperatorBillingInvalid
	}
	if limit <= 0 {
		limit = paging.DefaultLimit
	}
	limit = min(limit, paging.MaximumLimit)
	var out ProductPage
	err := s.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = paging.New[Product](nil)
		if err := requireBillingRole(ctx, tx, actorID, false); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM billing_products WHERE provider='stripe'`).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT code,catalog_ref,catalog_type,provider_price_id,provider_product_id,verified_unit_amount,verified_currency,verified_interval,active,version FROM billing_products WHERE provider='stripe' AND code>$1 ORDER BY code LIMIT $2`, after, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Product
			var metadata string
			var amount sql.NullInt64
			var currency, interval sql.NullString
			if err = rows.Scan(&p.Code, &metadata, &p.CatalogType, &p.ProviderPriceID, &p.ProviderProductID, &amount, &currency, &interval, &p.Active, &p.Version); err != nil {
				return err
			}
			if err = parseProductMetadata(metadata, &p); err != nil {
				return err
			}
			if p.DisplayName == "" {
				p.DisplayName = p.Code
			}
			p.UnitAmount = amount.Int64
			p.PriceVerified = amount.Valid && currency.Valid && interval.Valid
			p.Currency = currency.String
			p.Interval = interval.String
			out.Items = append(out.Items, p)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if len(out.Items) > limit {
			out.NextCursor = cursors.Cursor(out.Items[limit-1].Code)
			out.Items = out.Items[:limit]
		}
		return nil
	})
	return out, err
}

// requireBillingRole: billing reads, only an admin changes.
func requireBillingRole(ctx context.Context, tx *db.Tx, actor string, admin bool) error {
	var role string
	query := `SELECT role FROM operator_accounts WHERE id=$1 AND status='active'`
	if admin { // a change holds the role until it is stored
		query += ` FOR SHARE`
	}
	err := tx.QueryRow(ctx, query, actor).Scan(&role)
	if err == pgx.ErrNoRows {
		return ErrOperatorBillingForbidden
	}
	if err != nil {
		return err
	}
	if admin && role != "admin" {
		return ErrOperatorBillingForbidden
	}
	if !admin && role != "admin" && role != "billing" {
		return ErrOperatorBillingForbidden
	}
	return nil
}

// validStripePriceStructure also refuses a price of nothing: Free is the only free plan, and it is no product.
func validStripePriceStructure(p StripePrice) bool {
	if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.ProductID) == "" || p.UnitAmount <= 0 || !stripeCurrencyPattern.MatchString(p.Currency) {
		return false
	}
	switch p.Interval {
	case "one_time":
		return !p.Recurring && !p.Licensed
	case "month", "year":
		return p.Recurring && p.Licensed
	}
	return false
}
func operatorHash(v any) (string, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
func operationReplayTx[T any](ctx context.Context, tx *db.Tx, key, hash string, out *T) (bool, error) {
	var stored string
	var result []byte
	err := tx.QueryRow(ctx, `SELECT request_hash,result FROM billing_operator_operations WHERE idempotency_key=$1`, key).Scan(&stored, &result)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stored != hash {
		return true, ErrOperatorBillingConflict
	}
	if err = json.Unmarshal(result, out); err != nil {
		return true, err
	}
	return true, nil
}
func recordOperatorResult(ctx context.Context, tx *db.Tx, w *audit.Writer, key, kind, hash string, result any, event audit.Event) error {
	b, e := json.Marshal(result)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO billing_operator_operations(idempotency_key,actor_user_id,operation_type,target,request_hash,result) VALUES($1,$2,$3,$4,$5,$6)`, key, event.ActorUserID, kind, event.ResourceID, hash, string(b)); e != nil {
		var conflict *pgconn.PgError
		if errors.As(e, &conflict) && conflict.Code == "23505" {
			return ErrOperatorBillingConflict
		}
		return e
	}
	event.ActorType, event.IdempotencyKey = audit.ActorAdmin, "billing.operator:"+key
	return w.WriteTx(ctx, tx, event)
}

// productMetadata is billing_products.catalog_ref.
type productMetadata struct {
	DisplayName string `json:"display_name"`
	BytesAmount *int64 `json:"bytes_amount,omitempty"`
	Livemode    bool   `json:"livemode"`
	// InPortal: Stripe's billing page offers the price.
	InPortal bool `json:"in_portal,omitempty"`
}

func parseProductMetadata(raw string, p *Product) error {
	var m productMetadata
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return err
	}
	p.DisplayName, p.BytesAmount = m.DisplayName, m.BytesAmount
	return nil
}

func newBillingID() string { return "plan_" + uuid.NewString() }
