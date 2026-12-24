//go:build linux

package mobile

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// The app's Usage screen: the included traffic (console/lib/billing.ts fairUse) and the current period's traffic
// (console/components/usage/: the same window, path sums and per-machine sums), from the two endpoints the console
// reads. The numbers go out as bytes; the app words them.

const (
	usageTopMachines = 5
	// usageMaxBuckets is the most bars filled in between the first and last one: 90 days of hours.
	usageMaxBuckets = 90 * 24
)

// usageGet reads both, each on its own: one failing leaves the other. A part this account may not see (403), or this
// server does not have, is left out without an error. It fails as a whole when neither could be read, or the sign-in or app version was refused.
func (c *Core) usageGet(arguments) (any, error) {
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	now := serverclock.Now()
	out := map[string]any{"workspace": client.Workspace(), "at": now.UTC().Format(time.RFC3339)}

	billing, billingErr := usageBilling(ctx, client)
	// The console's fallbacks: the last 30 days when billing cannot be read, the calendar month without a period.
	period, start := "30d", now.Add(-30*24*time.Hour)
	if billingErr == nil {
		from, ends := allowanceWindow(billing)
		if period = "billing"; from.IsZero() {
			local := now.Local()
			period, from = "month", time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, local.Location())
		}
		start = from
		if included := includedTraffic(billing, ends); included != nil {
			out["included"] = included
		} else {
			billingErr = &api.ResponseDecodeError{Err: errors.New("billing answer names no usage")}
		}
	}
	usage, usageErr := client.Usage(ctx, start, now)
	if usageErr == nil {
		out["traffic"] = traffic(usage, period)
	}
	if err := done(); err != nil {
		return nil, err
	}

	var failures []error
	for _, part := range []struct {
		area, field, step string
		err               error
	}{
		{"usage_billing", "includedError", "Paperboat could not load the included traffic", billingErr},
		{"usage_traffic", "trafficError", "Paperboat could not load your traffic", usageErr},
	} {
		// A server without billing has no included traffic to show.
		if part.err == nil || refusedStatus(part.err) == http.StatusForbidden || missingOnServer(part.err) {
			c.succeeded(part.area)
			continue
		}
		failed := apiFailure(part.step, part.err)
		var u *userError
		if refusedStatus(part.err) == http.StatusUnauthorized || errors.As(failed, &u) && u.code == "update_required" {
			return nil, failed
		}
		failures = append(failures, failed)
		out[part.field] = c.shown(part.area, failed).text()
	}
	if len(failures) == 2 {
		return nil, failures[0]
	}
	return out, nil
}

func refusedStatus(err error) int {
	var refused *api.APIError
	if errors.As(err, &refused) {
		return refused.Status
	}
	return 0
}

func missingOnServer(err error) bool {
	var refused *api.APIError
	return errors.As(err, &refused) && refused.Code == serverfeature.MissingCode
}

// usageBilling is the selected workspace's Billing overview.
func usageBilling(ctx context.Context, client *api.Client) (api.WorkspaceBandwidth, error) {
	team := client.Workspace()
	if team == personalWorkspace.ID {
		team = ""
	}
	return client.WorkspaceBandwidth(ctx, team)
}

// allowanceWindow is the period the included traffic counts (console/lib/billing.ts allowanceWindow): the server's, else
// the plan's month; zero when neither is known (a yearly period is not the traffic's).
func allowanceWindow(b api.WorkspaceBandwidth) (start, end time.Time) {
	if !b.AllowanceEnd.IsZero() {
		return b.AllowanceStart, b.AllowanceEnd
	}
	if b.PeriodStart == nil || b.Product != nil && b.Product.Interval == "year" {
		return time.Time{}, time.Time{}
	}
	return *b.PeriodStart, time.Time{}
}

// includedTraffic is what the included-traffic card says (console fairUse); nil when how much was used is unknown.
func includedTraffic(b api.WorkspaceBandwidth, ends time.Time) map[string]any {
	ownEdges := b.Limits["publications"].SelfHosted
	if b.UsageBytes == nil {
		return nil
	}
	out := map[string]any{"usedBytes": *b.UsageBytes, "ownEdges": ownEdges}
	if ownEdges || b.AllowanceBytes == nil {
		return out
	}
	out["amountBytes"] = *b.AllowanceBytes + b.TopupBytesPurchased
	out["throttled"] = b.Throttled
	out["throttleMbit"] = b.SlowMbit
	if !ends.IsZero() {
		out["resetsAt"] = ends.UTC().Format(time.RFC3339)
	}
	return out
}

type pathBytes struct{ direct, relay, edge, other int64 }

// breakdown splits a total by path; what the paths leave of it is "other", so the parts add up (console trafficBreakdown).
func breakdown(t api.UsageTotals) pathBytes {
	var p pathBytes
	for _, path := range t.ByPath {
		switch n := path.Upload + path.Download; path.Mode {
		case "direct":
			p.direct += n
		case "relay":
			p.relay += n
		case "edge":
			p.edge += n
		}
	}
	p.other = max(0, t.Upload+t.Download-p.direct-p.relay-p.edge)
	return p
}

func (p pathBytes) row(out map[string]any) map[string]any {
	out["directBytes"], out["relayBytes"], out["edgeBytes"], out["otherBytes"] = p.direct, p.relay, p.edge, p.other
	return out
}

func traffic(u api.Usage, period string) map[string]any {
	// The allowance's split: only Paperboat's own relays and edges count toward it.
	var hostedRelay, hostedEdge int64
	for _, path := range u.Totals.ByPath {
		if path.Hosting != "managed" {
			continue
		}
		switch path.Mode {
		case "relay":
			hostedRelay += path.Upload + path.Download
		case "edge":
			hostedEdge += path.Upload + path.Download
		}
	}
	series, hourly := usageSeries(u)
	return breakdown(u.Totals).row(map[string]any{
		"period": period, "totalBytes": u.Totals.Upload + u.Totals.Download,
		"hostedRelayBytes": hostedRelay, "hostedEdgeBytes": hostedEdge,
		"series": series, "hourly": hourly, "machines": topMachines(u),
	})
}

// usageSeries is the server's hours or days with the empty ones between them filled in, so a day without traffic is a
// gap in the chart and not a missing bar. A window over 48 hours comes by day.
func usageSeries(u api.Usage) ([]map[string]any, bool) {
	slices.SortFunc(u.Series, func(a, b api.UsagePoint) int { return a.Start.Compare(b.Start) })
	step := 24 * time.Hour
	for i := 1; i < len(u.Series); i++ {
		if u.Series[i].Start.Sub(u.Series[i-1].Start) < step {
			step = time.Hour
		}
	}
	hourly := step == time.Hour
	rows := make([]map[string]any, 0, len(u.Series))
	add := func(start time.Time, p pathBytes) {
		rows = append(rows, p.row(map[string]any{"start": start.UTC().Format(time.RFC3339)}))
	}
	var next time.Time
	for _, point := range u.Series {
		for !next.IsZero() && next.Before(point.Start) && len(rows) < usageMaxBuckets {
			add(next, pathBytes{})
			next = next.Add(step)
		}
		add(point.Start, breakdown(point.UsageTotals))
		next = point.Start.Add(step)
	}
	return rows, hourly
}

// topMachines is the console's "By machine" table, its first rows: what each machine's resources carried together.
// Traffic on no machine counts in the totals only.
func topMachines(u api.Usage) []map[string]any {
	type row struct {
		id, name string
		bytes    int64
	}
	byID := map[string]*row{}
	for _, r := range u.Resources {
		if r.MachineID == "" {
			continue
		}
		m := byID[r.MachineID]
		if m == nil {
			m = &row{id: r.MachineID, name: firstNonEmpty(r.MachineName, r.MachineID)}
			byID[r.MachineID] = m
		}
		m.bytes += r.Upload + r.Download
	}
	all := make([]*row, 0, len(byID))
	for _, m := range byID {
		if m.bytes > 0 {
			all = append(all, m)
		}
	}
	slices.SortFunc(all, func(a, b *row) int { return cmp.Or(cmp.Compare(b.bytes, a.bytes), cmp.Compare(a.id, b.id)) })
	out := make([]map[string]any, 0, usageTopMachines)
	for _, m := range all[:min(len(all), usageTopMachines)] {
		out = append(out, map[string]any{"id": m.id, "name": m.name, "bytes": m.bytes})
	}
	return out
}
