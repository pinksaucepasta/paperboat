package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// offer is one price Paperboat sells at. A server with an empty catalogue starts with offers(); later prices are the admin's.
type offer struct {
	Code        string // also its lookup key in Stripe, after "paperboat-"
	Name        string
	CatalogType string
	Product     string // the product's id in Stripe
	ProductName string
	Interval    string
	Cents       int64
	BytesAmount *int64
}

func (o offer) lookupKey() string { return "paperboat-" + o.Code }

// offers is the one place that holds the starting prices, in US cents. What the plans include starts in limits.Default, and the
// add-ons' prices are settings (config.Business).
func offers(business config.Business) []offer {
	out := []offer{
		{Code: "pro-month", CatalogType: "personal_subscription", Product: "paperboat_pro", ProductName: "Paperboat Pro", Interval: "month", Cents: 800},
		{Code: "pro-year", CatalogType: "personal_subscription", Product: "paperboat_pro", ProductName: "Paperboat Pro", Interval: "year", Cents: 8000},
		{Code: "team-month", CatalogType: "team_subscription", Product: "paperboat_team", ProductName: "Paperboat Team", Interval: "month", Cents: 1500},
		{Code: "team-year", CatalogType: "team_subscription", Product: "paperboat_team", ProductName: "Paperboat Team", Interval: "year", Cents: 15000},
	}
	names := map[string]string{"sso": "SSO", "scim": "SCIM", "sso_scim": "SSO + SCIM"}
	for _, addon := range Addons {
		for _, interval := range []string{"month", "year"} {
			cents, _ := business.AddonPriceCents(addon, interval)
			out = append(out, offer{Code: AddonProductCode(addon, interval), CatalogType: AddonCatalog, Product: "paperboat_addon_" + addon, ProductName: "Paperboat " + names[addon], Interval: interval, Cents: cents})
		}
	}
	for i := range out {
		out[i].Name = out[i].ProductName + " (" + out[i].Interval + ")"
	}
	unit := TopupUnitBytes
	return append(out, offer{Code: "topup", Name: "100 GB of traffic", CatalogType: "top_up", Product: "paperboat_traffic", ProductName: "Paperboat 100 GB of traffic", Interval: "one_time", Cents: 500, BytesAmount: &unit})
}

// CatalogueProvider keeps the products and prices in Stripe.
type CatalogueProvider interface {
	// Live says that the key moves real money. Prices of the test mode and the live mode never mix.
	Live() bool
	// PricesByLookupKey finds the active prices with these lookup keys.
	PricesByLookupKey(ctx context.Context, keys []string) (map[string]StripePrice, error)
	// CreatePrice makes a price of the product, which it creates when Stripe has none, and gives it the lookup key.
	CreatePrice(ctx context.Context, in NewStripePrice, key string) (StripePrice, error)
	// OfferInPortal makes the billing page switch subscriptions between these prices only (product id to price ids).
	OfferInPortal(ctx context.Context, configuration string, prices map[string][]string) error
}

type NewStripePrice struct {
	ProductID, ProductName, LookupKey, Interval string
	Cents                                       int64
}

// StripePermissionError says that our Stripe key may not do something, and what to allow it.
type StripePermissionError struct{ Permission string }

func (e *StripePermissionError) Error() string {
	return "the Stripe key may not do this: allow it " + e.Permission + " in the Stripe dashboard"
}

func needs(permission string, err error) error {
	var refused StripeAPIError
	if errors.As(err, &refused) && refused.StatusCode == http.StatusForbidden {
		return &StripePermissionError{Permission: permission}
	}
	return err
}

func (c HTTPStripeClient) Live() bool {
	return strings.HasPrefix(c.APIKey, "sk_live_") || strings.HasPrefix(c.APIKey, "rk_live_")
}

type stripePriceResponse struct {
	ID, Object, Currency, Product, Type string
	Active                              bool
	LookupKey                           string `json:"lookup_key"`
	UnitAmount                          *int64 `json:"unit_amount"`
	Recurring                           *struct {
		Interval      string
		UsageType     string `json:"usage_type"`
		IntervalCount int    `json:"interval_count"`
	} `json:"recurring"`
}

// price checks what Stripe answered: a price for one unit, bought once or renewed every month or year.
func (p stripePriceResponse) price() (StripePrice, error) {
	if p.UnitAmount == nil {
		return StripePrice{}, errors.New("stripe price has no fixed amount")
	}
	out := StripePrice{ID: p.ID, ProductID: p.Product, Currency: strings.ToLower(p.Currency), Interval: "one_time", UnitAmount: *p.UnitAmount, Active: p.Active}
	switch {
	case p.Type == "one_time" && p.Recurring == nil:
	case p.Type == "recurring" && p.Recurring != nil && p.Recurring.UsageType == "licensed" && p.Recurring.IntervalCount == 1:
		out.Interval, out.Recurring, out.Licensed = p.Recurring.Interval, true, true
	default:
		return StripePrice{}, errors.New("stripe price is not a recurring licensed unit price")
	}
	if p.Object != "price" || !validStripePriceStructure(out) {
		return StripePrice{}, errors.New("stripe price has invalid identity, amount, currency or interval")
	}
	return out, nil
}

func (c HTTPStripeClient) PricesByLookupKey(ctx context.Context, keys []string) (map[string]StripePrice, error) {
	found := map[string]StripePrice{}
	for len(keys) > 0 { // Stripe takes ten keys at once
		query := url.Values{"active": {"true"}, "limit": {"100"}, "lookup_keys[]": keys[:min(len(keys), 10)]}
		keys = keys[min(len(keys), 10):]
		var page struct{ Data []stripePriceResponse }
		if err := c.do(ctx, http.MethodGet, "/v1/prices?"+query.Encode(), "", nil, &page); err != nil {
			return nil, needs("Prices: Write", err)
		}
		for _, p := range page.Data {
			price, err := p.price()
			if err != nil {
				return nil, fmt.Errorf("the Stripe price %s: %w", p.LookupKey, err)
			}
			found[p.LookupKey] = price
		}
	}
	return found, nil
}

func (c HTTPStripeClient) CreatePrice(ctx context.Context, in NewStripePrice, key string) (StripePrice, error) {
	var product struct{ ID string }
	err := c.do(ctx, http.MethodGet, "/v1/products/"+url.PathEscape(in.ProductID), "", nil, &product)
	var missing StripeAPIError
	if errors.As(err, &missing) && missing.StatusCode == http.StatusNotFound {
		err = c.do(ctx, http.MethodPost, "/v1/products", "paperboat-product-"+in.ProductID+"-"+thisHour(), url.Values{"id": {in.ProductID}, "name": {in.ProductName}}, &product)
	}
	if err != nil {
		return StripePrice{}, needs("Products: Write", err)
	}
	values := url.Values{"product": {in.ProductID}, "currency": {"usd"}, "unit_amount": {strconv.FormatInt(in.Cents, 10)}, "lookup_key": {in.LookupKey}, "transfer_lookup_key": {"true"}}
	if in.Interval != "one_time" {
		values.Set("recurring[interval]", in.Interval)
	}
	var out stripePriceResponse
	if err := c.do(ctx, http.MethodPost, "/v1/prices", key, values, &out); err != nil {
		return StripePrice{}, needs("Prices: Write", err)
	}
	price, err := out.price()
	if err != nil {
		return StripePrice{}, err
	}
	if price.UnitAmount != in.Cents || price.Currency != "usd" || price.Interval != in.Interval || price.ProductID != in.ProductID {
		return StripePrice{}, errors.New("stripe price response does not match request")
	}
	return price, nil
}

func (c HTTPStripeClient) OfferInPortal(ctx context.Context, configuration string, prices map[string][]string) error {
	const permission = "Customer portal: Write"
	path := "/v1/billing_portal/configurations/" + url.PathEscape(configuration)
	var now struct {
		Features struct {
			Update struct{ Enabled bool } `json:"subscription_update"`
		}
	}
	if err := c.do(ctx, http.MethodGet, path, "", nil, &now); err != nil {
		return needs(permission, err)
	}
	if !now.Features.Update.Enabled {
		return nil // the billing page switches nothing
	}
	values, n := url.Values{}, 0
	for product, ids := range prices {
		prefix := "features[subscription_update][products][" + strconv.Itoa(n) + "]"
		values.Set(prefix+"[product]", product)
		values[prefix+"[prices][]"] = ids
		n++
	}
	return needs(permission, c.do(ctx, http.MethodPost, path, "", values, &struct{ ID string }{}))
}

// CatalogueService fills the catalogue of a new server and keeps Stripe's billing page in step with it.
type CatalogueService struct {
	store    *db.DB
	stripe   CatalogueProvider
	business config.Business
	portals  PortalConfigurations
}

func NewCatalogueService(store *db.DB, stripe CatalogueProvider, business config.Business, portals PortalConfigurations) *CatalogueService {
	return &CatalogueService{store: store, stripe: stripe, business: business, portals: portals}
}

// sold is a price in our catalogue.
type sold struct {
	code, catalogType, productID, priceID, interval string
	cents                                           int64
	active, live, inPortal                          bool
}

// sells says that the price is one of the offer's, whatever its code.
func (o offer) sells(v sold) bool {
	return v.catalogType == o.CatalogType && v.interval == o.Interval && addonOfCode(v.code) == addonOfCode(o.Code)
}

func soldPrices(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]sold, error) {
	rows, err := q.Query(ctx, `SELECT code,catalog_type,provider_product_id,provider_price_id,coalesce(verified_interval,''),coalesce(verified_unit_amount,0),active,
 coalesce((catalog_ref::jsonb->>'livemode')::boolean,false),coalesce((catalog_ref::jsonb->>'in_portal')::boolean,false)
 FROM paperboat.billing_products WHERE provider='stripe' ORDER BY created_at,code`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v sold, err error) {
		return v, row.Scan(&v.code, &v.catalogType, &v.productID, &v.priceID, &v.interval, &v.cents, &v.active, &v.live, &v.inPortal)
	})
}

// Ensure gives a server that sells its catalogue: every offer it has no price for is found in Stripe by its lookup key, or created
// there, and stored. What is stored is never changed, so a second start and an admin's later price stay. Stripe answers a repeated
// creation with the same price, and the price id is unique here, so two servers doing it at once end with one row each.
func (s *CatalogueService) Ensure(ctx context.Context) error {
	stored, err := soldPrices(ctx, s.store.Pool())
	if err != nil {
		return err
	}
	live := s.stripe.Live()
	missing, replaces, keys := []offer{}, map[string]sold{}, []string{}
	for _, o := range offers(s.business) {
		var other sold
		have := false
		for _, v := range stored {
			if o.sells(v) {
				have = have || v.active && v.live == live
				if other.code == "" || v.active {
					other = v
				}
			}
		}
		if have {
			continue
		}
		if other.code != "" { // on sale in the other mode only: the same price is found or made in this one
			o.Cents = other.cents
			replaces[o.Code] = other
		}
		missing, keys = append(missing, o), append(keys, o.lookupKey())
	}
	if len(missing) > 0 {
		found, err := s.stripe.PricesByLookupKey(ctx, keys)
		if err != nil {
			return err
		}
		for _, o := range missing {
			price, ok := found[o.lookupKey()]
			if !ok || o.CatalogType == AddonCatalog && price.UnitAmount != o.Cents {
				if price, err = s.stripe.CreatePrice(ctx, o.newPrice(o.Cents), fmt.Sprintf("paperboat-catalogue-%s-%d-%s", o.Code, o.Cents, thisHour())); err != nil {
					return err
				}
			}
			if price.Interval != o.Interval {
				return fmt.Errorf("the Stripe price %s does not fit: it is %d cents, %s", o.lookupKey(), price.UnitAmount, price.Interval)
			}
			if old, ok := replaces[o.Code]; ok {
				_, err = s.store.Pool().Exec(ctx, `UPDATE paperboat.billing_products SET provider_product_id=$2,provider_price_id=$3,catalog_ref=$4,verified_unit_amount=$5,verified_currency=$6,verified_interval=$7,active=true,version=version+1,updated_at=now() WHERE code=$1 AND provider_price_id=$8`,
					old.code, price.ProductID, price.ID, o.metadata(live), price.UnitAmount, price.Currency, price.Interval, old.priceID)
			} else {
				_, err = insertPrice(ctx, s.store.Pool(), o, o.Code, price, live)
			}
			if err != nil {
				return err
			}
			slog.InfoContext(ctx, "billing: price added to the catalogue", "code", o.Code, "price_id", price.ID, "live", live)
		}
	}
	return s.syncPortals(ctx)
}

// thisHour ends an idempotency key: Stripe repeats its answer for a day, a failure too.
func thisHour() string { return time.Now().UTC().Format("2006010215") }

func (o offer) newPrice(cents int64) NewStripePrice {
	return NewStripePrice{ProductID: o.Product, ProductName: o.ProductName, LookupKey: o.lookupKey(), Interval: o.Interval, Cents: cents}
}

func (o offer) metadata(live bool) string {
	metadata, _ := json.Marshal(productMetadata{DisplayName: o.Name, BytesAmount: o.BytesAmount, Livemode: live})
	return string(metadata)
}

func insertPrice(ctx context.Context, tx interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, o offer, code string, price StripePrice, live bool) (added bool, err error) {
	tag, err := tx.Exec(ctx, `INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active,verified_unit_amount,verified_currency,verified_interval)
 VALUES($1,$2,'stripe',$3,$4,$5,$6,true,$7,$8,$9) ON CONFLICT DO NOTHING`, newBillingID(), code, price.ProductID, price.ID, o.CatalogType, o.metadata(live), price.UnitAmount, price.Currency, price.Interval)
	return tag.RowsAffected() == 1, err
}

// syncPortals makes Stripe's billing page offer the plans' current prices, once for each change of a price. Only the catalogue worker
// runs it, on one server at a time.
func (s *CatalogueService) syncPortals(ctx context.Context) error {
	stored, err := soldPrices(ctx, s.store.Pool())
	if err != nil {
		return err
	}
	for catalogType, configuration := range map[string]string{"personal_subscription": s.portals.Personal, "team_subscription": s.portals.Team} {
		current, codes, changed := map[string][]string{}, []string{}, false
		for _, v := range stored {
			if v.catalogType == catalogType && v.active && v.live == s.stripe.Live() {
				current[v.productID] = append(current[v.productID], v.priceID)
				codes, changed = append(codes, v.code), changed || !v.inPortal
			}
		}
		if configuration == "" || !changed {
			continue
		}
		if err := s.stripe.OfferInPortal(ctx, configuration, current); err != nil {
			return fmt.Errorf("offer the current prices on the billing page: %w", err)
		}
		if _, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.billing_products SET catalog_ref=(catalog_ref::jsonb||'{"in_portal":true}')::text WHERE code=ANY($1)`, codes); err != nil {
			return err
		}
	}
	return nil
}
