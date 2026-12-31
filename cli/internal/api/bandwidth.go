package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// WorkspaceBandwidth is the included traffic and fair-use state reported by Billing.
type WorkspaceBandwidth struct {
	Throttled      bool       `json:"throttled"`
	SlowMbit       float64    `json:"throttle_mbit"`
	AllowanceStart time.Time  `json:"allowance_period_start"`
	AllowanceEnd   time.Time  `json:"allowance_period_end"`
	PeriodStart    *time.Time `json:"period_start"`
	// UsageBytes is nil when the answer names no amount: unknown, never zero. AllowanceBytes is nil without one.
	UsageBytes          *int64 `json:"usage_bytes"`
	AllowanceBytes      *int64 `json:"allowance_bytes"`
	TopupBytesPurchased int64  `json:"topup_bytes_purchased"`
	// RelayMbit is a relay's speed until the pool is used up. AllowanceSeats is zero except on a paid team.
	RelayMbit        float64 `json:"relay_mbit"`
	AllowanceSeats   int     `json:"allowance_seats"`
	AllowancePerSeat int64   `json:"allowance_per_seat_bytes"`
	// CanManage says this account may change the plan; Granted that an operator gave it.
	CanManage bool `json:"can_manage"`
	Granted   bool `json:"granted"`
	// BrowserSignInRequired is the Free plan's rule: a public link signs browsers in first.
	BrowserSignInRequired bool `json:"browser_sign_in_required"`
	Product               *struct {
		Interval string `json:"interval"`
	} `json:"product"`
	// Limits' self_hosted says a kind is unlimited because the workspace runs its own edges.
	Limits map[string]struct {
		SelfHosted bool `json:"self_hosted"`
	} `json:"limits"`
}

// UsageBytes is traffic by direction.
type UsageBytes struct {
	Upload   int64 `json:"upload_bytes"`
	Download int64 `json:"download_bytes"`
}

// UsagePath is the traffic of one path (direct, relay or edge) on one hosting (managed, self_hosted).
type UsagePath struct {
	Mode    string `json:"mode"`
	Hosting string `json:"hosting"`
	UsageBytes
}

// UsageTotals is traffic in total and by path.
type UsageTotals struct {
	UsageBytes
	ByPath []UsagePath `json:"by_path"`
}

// UsageResource is one resource's traffic and the machine it is on ("" for none).
type UsageResource struct {
	Kind        string      `json:"resource_kind"`
	ID          string      `json:"resource_id"`
	RouteID     string      `json:"resource_route_id"`
	Name        string      `json:"resource_name"`
	MachineID   string      `json:"machine_id"`
	MachineName string      `json:"machine_name"`
	Paths       []UsagePath `json:"paths"`
	UsageBytes
}

// UsagePoint is one hour's or day's traffic.
type UsagePoint struct {
	Start time.Time `json:"start"`
	UsageTotals
}

// Usage is the workspace's measured traffic over a window: in total, by resource and by hour or day.
type Usage struct {
	// Coverage.Native is false when direct traffic is only partly measured.
	Coverage struct {
		Native bool `json:"native"`
	} `json:"coverage"`
	Totals    UsageTotals     `json:"totals"`
	Resources []UsageResource `json:"items"`
	Series    []UsagePoint    `json:"series"`
}

// Usage is the client's workspace's traffic from start to end (at most 90 days), with every resource; with a
// machineID, that machine's traffic alone.
func (c *Client) Usage(ctx context.Context, start, end time.Time, machineID string) (Usage, error) {
	query := url.Values{"start": {start.UTC().Format(time.RFC3339)}, "end": {end.UTC().Format(time.RFC3339)}, "limit": {"200"}}
	if w := c.Workspace(); w != "" {
		query.Set("workspace", w)
	}
	if machineID != "" {
		query.Set("machine_id", machineID)
	}
	var all Usage
	for offset := 0; ; {
		var page struct {
			Usage
			Pagination struct {
				NextOffset *int `json:"next_offset"`
			} `json:"pagination"`
		}
		query.Set("offset", strconv.Itoa(offset))
		if err := c.do(ctx, http.MethodGet, "/v1/usage?"+query.Encode(), nil, &page); err != nil {
			return Usage{}, err
		}
		if offset == 0 {
			all = page.Usage
		} else {
			all.Resources = append(all.Resources, page.Resources...)
		}
		next := page.Pagination.NextOffset
		if next == nil {
			return all, nil
		}
		if *next <= offset {
			return Usage{}, &ResponseDecodeError{Err: errors.New("usage pages did not advance")}
		}
		offset = *next
	}
}

func (c *Client) WorkspaceBandwidth(ctx context.Context, teamID string) (WorkspaceBandwidth, error) {
	path := "/v1/billing/workspaces/personal"
	if teamID != "" {
		path = "/v1/billing/workspaces/teams/" + url.PathEscape(teamID)
	}
	var bandwidth WorkspaceBandwidth
	err := c.do(ctx, http.MethodGet, path, nil, &bandwidth)
	return bandwidth, err
}

// WorkspaceLimit is one cap Billing reports. Limit is nil where unlimited; Min is a range's lower bound.
type WorkspaceLimit struct {
	Used  int  `json:"used"`
	Limit *int `json:"limit"`
	Min   *int `json:"min,omitempty"`
}

// WorkspaceLimits is the caps of a Billing overview, by kind (such as "seats").
type WorkspaceLimits struct {
	Limits map[string]WorkspaceLimit `json:"limits"`
}

// PersonalWorkspaceLimits returns the caps in the personal Billing overview.
func (c *Client) PersonalWorkspaceLimits(ctx context.Context) (WorkspaceLimits, error) {
	var limits WorkspaceLimits
	err := c.do(ctx, http.MethodGet, "/v1/billing/workspaces/personal", nil, &limits)
	return limits, err
}
