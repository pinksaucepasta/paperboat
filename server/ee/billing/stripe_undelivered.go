package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
)

// maxUndeliveredEvents bounds one catch-up. Stripe keeps events for 30 days.
const maxUndeliveredEvents = 5000

// UndeliveredEvents lists the events Stripe could not deliver, oldest first.
// https://docs.stripe.com/webhooks/process-undelivered-events
func (c HTTPStripeClient) UndeliveredEvents(ctx context.Context) ([]StripeWebhook, error) {
	var events []StripeWebhook
	after := ""
	for {
		var page struct {
			Data    []StripeWebhook `json:"data"`
			HasMore bool            `json:"has_more"`
		}
		// 25 events stay well below stripeMaxResponseBody.
		query := url.Values{"delivery_success": {"false"}, "limit": {"25"}}
		if after != "" {
			query.Set("starting_after", after)
		}
		if err := c.do(ctx, http.MethodGet, "/v1/events?"+query.Encode(), "", nil, &page); err != nil {
			return nil, err
		}
		events = append(events, page.Data...)
		if !page.HasMore || len(page.Data) == 0 {
			break
		}
		if len(events) >= maxUndeliveredEvents {
			slog.WarnContext(ctx, "billing: more undelivered stripe events than one catch-up takes; the oldest are left out", "taken", len(events))
			break
		}
		after = page.Data[len(page.Data)-1].ID
	}
	slices.Reverse(events)
	return events, nil
}

// FetchUndelivered works through the events Stripe could not deliver, as the webhook would have. One already handled is
// known by its id. One that fails does not keep the others.
func (s *WorkspaceService) FetchUndelivered(ctx context.Context) error {
	source, ok := s.stripe.(interface {
		UndeliveredEvents(context.Context) ([]StripeWebhook, error)
	})
	if !ok {
		return ErrStripeUnavailable
	}
	events, err := source.UndeliveredEvents(ctx)
	if err != nil {
		return fmt.Errorf("list undelivered stripe events: %w", err)
	}
	var failures error
	for _, event := range events {
		if _, err = s.HandleWebhook(ctx, event); err != nil {
			failures = errors.Join(failures, fmt.Errorf("undelivered stripe event %s: %w", event.ID, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failures, ctx.Err()) // cut short, the rest is still to come: not caught up
}
