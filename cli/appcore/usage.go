//go:build linux

package appcore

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

// The app's Usage screen, the console's Usage page (console/components/usage/): the included traffic (fair-use.tsx,
// allowance.tsx, console/lib/billing.ts), one period's traffic in total, by path, over time and by machine or resource
// (usage-page.tsx, traffic.tsx), from the endpoints the console reads. Numbers go out as bytes; the app words them.

const (
	// usageMaxBuckets is the most bars a window is filled with: 90 days of hours.
	usageMaxBuckets = 90 * 24
	// Whose relays and edges carried the traffic (console TrafficSource); direct traffic used none.
	sourceAll     = "all"
	sourceManaged = "managed"
	sourceOwn     = "self_hosted"
)

// The periods beside the billing one (console/lib/usage-period.ts), in the order shown.
var usagePeriods = []struct {
	name   string
	length time.Duration
}{{"24h", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}, {"30d", 30 * 24 * time.Hour}}

// usageGet reads the page for a period (absent: the console's default) and, with a machine, for that machine alone.
// The included traffic and the traffic are read on their own: one failing leaves the other. A part this account may not
// see (403), or this server does not have, is left out without an error, and noBilling says that this server sells no
// plans. It fails as a whole when neither could be read, or the sign-in or app version was refused.
func (c *Core) usageGet(a arguments) (any, error) {
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	now := serverclock.Now()
	machine := a.str("machine")
	out := map[string]any{"workspace": client.Workspace(), "at": now.UTC().Format(time.RFC3339)}

	var billing api.WorkspaceBandwidth
	var billingErr error
	sells := false
	configuration, cfgErr := client.ClientConfiguration(ctx)
	if cfgErr != nil {
		failed := apiFailure("Paperboat could not ask the server what it has", cfgErr)
		var u *userError
		if refusedStatus(cfgErr) == http.StatusUnauthorized || errors.As(failed, &u) && u.code == "update_required" {
			return nil, failed
		}
		// Without client-configuration we cannot tell if this server sells plans, so do not ask Billing.
		billingErr = cfgErr
		sells = true
	} else if slices.Contains(configuration.Features, serverfeature.Billing) {
		sells = true
		billing, billingErr = usageBilling(ctx, client)
		if missingOnServer(billingErr) {
			sells = false
		}
	} else {
		billingErr = &api.APIError{Status: http.StatusNotFound, Code: serverfeature.MissingCode}
	}
	if !sells {
		out["noBilling"] = true
	}
	// What the included traffic counts from; zero without billing.
	var since, ends time.Time
	var billingPeriod string
	if billingErr == nil {
		billingPeriod = "billing"
		if since, ends = allowanceWindow(billing); since.IsZero() {
			local := now.Local()
			billingPeriod, since = "month", time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, local.Location())
		}
	}
	period, start, periods := usagePeriod(a.str("period"), billingPeriod, since, now)
	out["period"], out["periods"] = period, periods

	var card map[string]any
	if billingErr == nil && machine == "" {
		if billing.UsageBytes == nil {
			billingErr = &api.ResponseDecodeError{Err: errors.New("billing answer names no usage")}
		} else if card = fairUse(billing, ends); card != nil {
			out["included"] = card
		}
	}
	usage, usageErr := client.Usage(ctx, start, now, machine)
	if usageErr == nil {
		out["traffic"] = traffic(usage, sells, machine == "", start, now)
	}
	// The included traffic's relay and edge split counts its own window, whatever period is shown.
	if card != nil && card["ownEdges"] == false {
		window, windowErr := usage, usageErr
		if period != billingPeriod {
			window, windowErr = client.Usage(ctx, since, now, "")
		}
		switch {
		case windowErr == nil:
			split := breakdown(window.Totals, sourceManaged)
			out["split"] = map[string]any{"relayBytes": split.relay, "edgeBytes": split.edge}
		case refusedStatus(windowErr) != http.StatusForbidden:
			out["splitFailed"] = true
		}
	}
	if err := done(); err != nil {
		return nil, err
	}
	if machine != "" {
		billingErr = nil // a machine's page has no included traffic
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

// usagePeriod is the period to read and the ones to offer: billingPeriod ("billing" or "month", "" without billing)
// first and by default, else the last 30 days (console useTraffic).
func usagePeriod(wanted, billingPeriod string, since, now time.Time) (string, time.Time, []string) {
	var periods []string
	if billingPeriod != "" {
		periods = append(periods, billingPeriod)
		if wanted == "" || wanted == "billing" || wanted == "month" {
			return billingPeriod, since, usageNames(periods)
		}
	}
	for _, p := range usagePeriods {
		if p.name == wanted {
			return p.name, now.Add(-p.length), usageNames(periods)
		}
	}
	if billingPeriod != "" {
		return billingPeriod, since, usageNames(periods)
	}
	return "30d", now.Add(-30 * 24 * time.Hour), usageNames(periods)
}

func usageNames(first []string) []string {
	for _, p := range usagePeriods {
		first = append(first, p.name)
	}
	return first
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

// fairUse is what the included-traffic card says (console fairUse); nil when the workspace has no included amount.
func fairUse(b api.WorkspaceBandwidth, ends time.Time) map[string]any {
	out := map[string]any{"usedBytes": *b.UsageBytes, "ownEdges": b.Limits["publications"].SelfHosted}
	if out["ownEdges"] == true {
		return out
	}
	if b.AllowanceBytes == nil {
		return nil
	}
	amount := *b.AllowanceBytes + b.TopupBytesPurchased
	out["amountBytes"] = amount
	out["throttled"] = b.Throttled
	out["throttleMbit"], out["relayMbit"] = b.SlowMbit, b.RelayMbit
	out["seats"], out["perSeatBytes"] = b.AllowanceSeats, b.AllowancePerSeat
	// Slowed, or 80% used: the card offers more (to who may buy it).
	out["nearly"] = b.Throttled || amount <= 0 || float64(*b.UsageBytes) >= 0.8*float64(amount)
	out["canBuy"], out["granted"] = b.CanManage, b.Granted
	if !ends.IsZero() {
		out["resetsAt"] = ends.UTC().Format(time.RFC3339)
	}
	return out
}

type pathBytes struct{ direct, relay, edge, other int64 }

func (p pathBytes) row(out map[string]any) map[string]any {
	out["directBytes"], out["relayBytes"], out["edgeBytes"], out["otherBytes"] = p.direct, p.relay, p.edge, p.other
	return out
}

type trafficSum struct {
	up, down int64
	pathBytes
}

func (t *trafficSum) add(path api.UsagePath) {
	t.up += path.Upload
	t.down += path.Download
	switch n := path.Upload + path.Download; path.Mode {
	case "direct":
		t.direct += n
	case "relay":
		t.relay += n
	case "edge":
		t.edge += n
	}
}

// breakdown is one source's traffic split by path (console trafficBreakdown). Over all sources, what the paths leave of
// the total is "other", so the parts add up.
func breakdown(t api.UsageTotals, source string) trafficSum {
	var sum trafficSum
	for _, path := range t.ByPath {
		if source == sourceAll || path.Hosting == source {
			sum.add(path)
		}
	}
	if source == sourceAll {
		sum.up, sum.down = t.Upload, t.Download
		sum.other = max(0, sum.up+sum.down-sum.direct-sum.relay-sum.edge)
	}
	return sum
}

// traffic is the page below the included traffic, once per source that can be chosen. The choice of relays and edges is
// there on a server with billing, and elsewhere once the workspace's own nodes carried something (console usage-page).
func traffic(u api.Usage, sells, perMachine bool, start, now time.Time) map[string]any {
	sources := []string{sourceAll}
	if sells || slices.ContainsFunc(u.Totals.ByPath, func(p api.UsagePath) bool { return p.Hosting == sourceOwn }) {
		sources = append(sources, sourceManaged, sourceOwn)
	}
	slices.SortFunc(u.Series, func(a, b api.UsagePoint) int { return a.Start.Compare(b.Start) })
	hourly := now.Sub(start) <= 48*time.Hour // the server buckets a longer window by UTC day
	views := map[string]any{}
	for _, source := range sources {
		total := breakdown(u.Totals, source)
		views[source] = total.row(map[string]any{
			// Download is what others get from the machines, so it is what they sent.
			"totalBytes": total.up + total.down, "sentBytes": total.down, "receivedBytes": total.up,
			"series": usageSeries(u.Series, source, hourly, start, now), "rows": usageRows(u.Resources, source, perMachine),
		})
	}
	return map[string]any{"approximate": !u.Coverage.Native, "hourly": hourly, "views": views}
}

// usageSeries is every hour or day of the window, the server's (sorted) with the empty ones filled in, so the chart
// covers the whole period and one day of traffic is one bar in it.
func usageSeries(points []api.UsagePoint, source string, hourly bool, start, now time.Time) []map[string]any {
	step := 24 * time.Hour
	if hourly {
		step = time.Hour
	}
	rows := make([]map[string]any, 0, len(points))
	add := func(at time.Time, p pathBytes) {
		rows = append(rows, p.row(map[string]any{"start": at.UTC().Format(time.RFC3339)}))
	}
	next := start.UTC().Truncate(step)
	fill := func(before time.Time) {
		for next.Before(before) && len(rows) < usageMaxBuckets {
			add(next, pathBytes{})
			next = next.Add(step)
		}
	}
	for _, point := range points {
		fill(point.Start)
		add(point.Start, breakdown(point.UsageTotals, source).pathBytes)
		next = point.Start.Add(step)
	}
	fill(now)
	return rows
}

// usageRows is the ranked table (console rowsOf): one row per machine, or per resource on a machine's page; with a
// source, only its traffic. Most first.
func usageRows(resources []api.UsageResource, source string, perMachine bool) []map[string]any {
	type row struct {
		id, name, kind string
		trafficSum
	}
	var all []*row
	byKey := map[string]*row{}
	for _, r := range resources {
		own := breakdown(api.UsageTotals{UsageBytes: r.UsageBytes, ByPath: r.Paths}, source)
		if source != sourceAll && own.up == 0 && own.down == 0 {
			continue
		}
		key, id, name, kind := r.MachineID, r.MachineID, r.MachineName, ""
		if perMachine && r.MachineID == "" {
			if r.Kind == "tunnel" && r.Name != "" {
				key, name = "tunnel:"+r.ID, r.Name
			} else {
				key, name = "removed", ""
			}
		} else if !perMachine {
			key, id = r.Kind+":"+r.ID+":"+r.RouteID, r.ID
			kind = r.Kind
			if r.Kind == "route" {
				name = ""
			} else {
				name = firstNonEmpty(r.Name, r.ID)
			}
		}
		m := byKey[key]
		if m == nil {
			rowName := name
			if id != "" && r.Kind != "route" {
				rowName = firstNonEmpty(name, id)
			}
			m = &row{id: id, name: rowName, kind: kind}
			byKey[key] = m
			all = append(all, m)
		}
		m.up += own.up
		m.down += own.down
		// The row's bar is its paths', without "other".
		m.direct += own.direct
		m.relay += own.relay
		m.edge += own.edge
	}
	slices.SortStableFunc(all, func(a, b *row) int { return cmp.Compare(b.up+b.down, a.up+a.down) })
	out := make([]map[string]any, 0, len(all))
	for _, m := range all {
		out = append(out, map[string]any{
			"id": m.id, "name": m.name, "kind": m.kind, "upBytes": m.up, "downBytes": m.down,
			"directBytes": m.direct, "relayBytes": m.relay, "edgeBytes": m.edge,
		})
	}
	return out
}
