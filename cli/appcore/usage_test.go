//go:build linux

package appcore

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

const usageBillingAnswer = `{"data":{"usage_bytes":1328000000,"allowance_bytes":8000000000,"topup_bytes_purchased":1000000000,
"throttled":false,"throttle_mbit":1,"relay_mbit":20,"can_manage":true,"granted":false,
"allowance_period_start":"2026-12-03T00:00:00Z","allowance_period_end":"2027-01-03T00:00:00Z",
"limits":{"publications":{"used":1,"limit":5}}}}`

// Days 4 and 6 of the period (none on the 5th), machines in two resources each, and one resource on no machine.
const usageAnswer = `{"data":{"coverage":{"native":true},"totals":{"upload_bytes":400,"download_bytes":600,"by_path":[
{"mode":"direct","hosting":"none","upload_bytes":100,"download_bytes":200},
{"mode":"relay","hosting":"managed","upload_bytes":100,"download_bytes":100},
{"mode":"relay","hosting":"self_hosted","upload_bytes":50,"download_bytes":50},
{"mode":"edge","hosting":"managed","upload_bytes":100,"download_bytes":200}]},
"series":[
{"start":"2026-12-06T00:00:00Z","upload_bytes":10,"download_bytes":20,"by_path":[{"mode":"edge","hosting":"managed","upload_bytes":10,"download_bytes":20}]},
{"start":"2026-12-04T00:00:00Z","upload_bytes":1,"download_bytes":2,"by_path":[{"mode":"direct","hosting":"none","upload_bytes":1,"download_bytes":2}]}],
"items":[
{"resource_kind":"terminal","resource_id":"t1","resource_name":"work","machine_id":"mch_b","machine_name":"nas","upload_bytes":10,"download_bytes":10,
"paths":[{"mode":"direct","hosting":"none","upload_bytes":10,"download_bytes":10}]},
{"resource_kind":"tunnel","resource_id":"p1","resource_name":"api","machine_id":"mch_a","machine_name":"homelab","upload_bytes":100,"download_bytes":100,
"paths":[{"mode":"relay","hosting":"self_hosted","upload_bytes":50,"download_bytes":50},{"mode":"edge","hosting":"managed","upload_bytes":50,"download_bytes":50}]},
{"resource_kind":"ssh","resource_id":"s1","resource_name":"","machine_id":"mch_b","machine_name":"nas","upload_bytes":200,"download_bytes":200,
"paths":[{"mode":"relay","hosting":"managed","upload_bytes":200,"download_bytes":200}]},
{"resource_kind":"file_transfer","resource_id":"f1","resource_name":"backup","machine_id":"","machine_name":"","upload_bytes":30,"download_bytes":20,
"paths":[{"mode":"direct","hosting":"none","upload_bytes":30,"download_bytes":20}]},
{"resource_kind":"exec","resource_id":"e1","resource_name":"","machine_id":"mch_idle","machine_name":"idle","upload_bytes":0,"download_bytes":0,"paths":[]}]}}`

type usageRow struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	UpBytes    int64  `json:"upBytes"`
	DownBytes  int64  `json:"downBytes"`
	RelayBytes int64  `json:"relayBytes"`
	EdgeBytes  int64  `json:"edgeBytes"`
}

type usageViewReply struct {
	TotalBytes    int64 `json:"totalBytes"`
	SentBytes     int64 `json:"sentBytes"`
	ReceivedBytes int64 `json:"receivedBytes"`
	DirectBytes   int64 `json:"directBytes"`
	RelayBytes    int64 `json:"relayBytes"`
	EdgeBytes     int64 `json:"edgeBytes"`
	OtherBytes    int64 `json:"otherBytes"`
	Series        []struct {
		Start     string `json:"start"`
		EdgeBytes int64  `json:"edgeBytes"`
	} `json:"series"`
	Rows []usageRow `json:"rows"`
}

type usageReply struct {
	Workspace     string   `json:"workspace"`
	NoBilling     bool     `json:"noBilling"`
	Period        string   `json:"period"`
	Periods       []string `json:"periods"`
	IncludedError string   `json:"includedError"`
	TrafficError  string   `json:"trafficError"`
	SplitFailed   bool     `json:"splitFailed"`
	Split         *struct {
		RelayBytes int64 `json:"relayBytes"`
		EdgeBytes  int64 `json:"edgeBytes"`
	} `json:"split"`
	Included *struct {
		UsedBytes   int64  `json:"usedBytes"`
		AmountBytes *int64 `json:"amountBytes"`
		OwnEdges    bool   `json:"ownEdges"`
		Nearly      bool   `json:"nearly"`
		CanBuy      bool   `json:"canBuy"`
		ResetsAt    string `json:"resetsAt"`
	} `json:"included"`
	Traffic *struct {
		Approximate bool                      `json:"approximate"`
		Hourly      bool                      `json:"hourly"`
		Views       map[string]usageViewReply `json:"views"`
	} `json:"traffic"`
}

// usageCore answers Billing with billing and Usage with usage: a body, or a status to refuse with when it is a number.
func usageCore(t *testing.T, billing, usage any, seen *[]string) *Core {
	t.Helper()
	answer := func(w http.ResponseWriter, a any) {
		if a == serverfeature.MissingCode {
			refuse(w, http.StatusNotFound, serverfeature.MissingCode)
			return
		}
		if status, ok := a.(int); ok {
			refuse(w, status, "refused_for_test")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, a.(string))
	}
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/client-configuration":
			features := `["billing"]`
			if billing == serverfeature.MissingCode {
				features = `[]`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","features":`+features+`}}`)
		case strings.HasPrefix(r.URL.Path, "/v1/billing/workspaces/"):
			if seen != nil {
				*seen = append(*seen, r.URL.Path)
			}
			answer(w, billing)
		case r.URL.Path == "/v1/usage":
			if seen != nil {
				q := r.URL.Query()
				asked := "workspace=" + q.Get("workspace") + " start=" + q.Get("start") + " limit=" + q.Get("limit")
				if m := q.Get("machine_id"); m != "" {
					asked += " machine=" + m
				}
				*seen = append(*seen, asked)
			}
			answer(w, usage)
		default:
			refuse(w, http.StatusNotFound, "not_found")
		}
	})
	return c
}

func usageOf(t *testing.T, c *Core, args ...string) usageReply {
	t.Helper()
	out, err := c.Call("usage.get", append(args, `{}`)[0])
	if err != nil {
		t.Fatal(err)
	}
	var reply usageReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestUsageGetReadsAsTheConsoleDoes(t *testing.T) {
	var seen []string
	reply := usageOf(t, usageCore(t, usageBillingAnswer, usageAnswer, &seen))
	want := []string{"/v1/billing/workspaces/personal", "workspace=personal start=2026-12-03T00:00:00Z limit=200"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("asked %q, want %q", seen, want)
	}
	in := reply.Included
	if in == nil || in.UsedBytes != 1328000000 || in.AmountBytes == nil || *in.AmountBytes != 9000000000 || in.OwnEdges || in.Nearly || !in.CanBuy || in.ResetsAt != "2027-01-03T00:00:00Z" {
		t.Fatalf("included = %+v", in)
	}
	if reply.Split == nil || reply.Split.RelayBytes != 200 || reply.Split.EdgeBytes != 300 {
		t.Fatalf("split = %+v", reply.Split)
	}
	if reply.Period != "billing" || strings.Join(reply.Periods, " ") != "billing 24h 7d 30d" || reply.Traffic == nil || reply.Traffic.Approximate || reply.Traffic.Hourly {
		t.Fatalf("periods = %q %q %+v", reply.Period, reply.Periods, reply.Traffic)
	}
	all := reply.Traffic.Views["all"]
	if all.TotalBytes != 1000 || all.SentBytes != 600 || all.ReceivedBytes != 400 || all.DirectBytes != 300 || all.RelayBytes != 300 || all.EdgeBytes != 300 || all.OtherBytes != 100 {
		t.Fatalf("all = %+v", all)
	}
	// From the period's start, the day without traffic there and empty between the two with some.
	if len(all.Series) < 4 || all.Series[0].Start != "2026-12-03T00:00:00Z" || all.Series[2].Start != "2026-12-05T00:00:00Z" || all.Series[2].EdgeBytes != 0 || all.Series[3].EdgeBytes != 30 {
		t.Fatalf("series = %+v", all.Series)
	}
	// console rowsOf: a machine's resources together, traffic on no machine as a row, an idle machine too.
	var rows []string
	for _, r := range all.Rows {
		rows = append(rows, r.ID+"/"+r.Name)
	}
	if strings.Join(rows, " ") != "mch_b/nas mch_a/homelab / mch_idle/idle" || all.Rows[0].UpBytes != 210 || all.Rows[0].RelayBytes != 400 {
		t.Fatalf("rows = %+v", all.Rows)
	}
	// A row's bar is that row's own paths.
	if b, a := all.Rows[0], all.Rows[1]; b.EdgeBytes != 0 || a.RelayBytes != 100 || a.EdgeBytes != 100 {
		t.Fatalf("rows' paths = %+v %+v", b, a)
	}
	// With a source, only its traffic and only the machines that have some of it.
	own := reply.Traffic.Views["self_hosted"]
	if own.TotalBytes != 100 || own.DirectBytes != 0 || own.RelayBytes != 100 || len(own.Rows) != 1 || own.Rows[0].Name != "homelab" || own.Rows[0].EdgeBytes != 0 {
		t.Fatalf("own nodes = %+v", own)
	}
}

// console/lib/traffic-breakdown.test.ts, the same numbers.
func TestBreakdownAsTheConsole(t *testing.T) {
	path := func(mode, hosting string, n int64) api.UsagePath {
		return api.UsagePath{Mode: mode, Hosting: hosting, UsageBytes: api.UsageBytes{Upload: n, Download: n}}
	}
	totals := api.UsageTotals{UsageBytes: api.UsageBytes{Upload: 100, Download: 100}, ByPath: []api.UsagePath{
		path("direct", "none", 30), path("relay", "managed", 20), path("relay", "self_hosted", 10), path("edge", "managed", 25),
	}}
	// The parts always add up to the total: what no path explains is shown, not dropped.
	if got := breakdown(totals, sourceAll); got != (trafficSum{100, 100, pathBytes{60, 60, 50, 30}}) {
		t.Fatalf("all = %+v", got)
	}
	// A source counts only its own relays and edges, never direct traffic.
	if got := breakdown(totals, sourceManaged); got != (trafficSum{45, 45, pathBytes{0, 40, 50, 0}}) {
		t.Fatalf("managed = %+v", got)
	}
	if got := breakdown(totals, sourceOwn); got.pathBytes != (pathBytes{0, 20, 0, 0}) {
		t.Fatalf("self-hosted = %+v", got)
	}
}

// Who sees which choice of relays and edges, and whether there is billing at all.
func TestUsageTellsServersApart(t *testing.T) {
	usage := func(paths string) string {
		return `{"data":{"totals":{"upload_bytes":0,"download_bytes":30,"by_path":[` + paths + `]},"series":[],"items":[]}}`
	}
	server := `{"mode":"relay","hosting":"managed","download_bytes":10}`
	own := `{"mode":"edge","hosting":"self_hosted","download_bytes":20}`
	for name, tc := range map[string]struct {
		billing   any
		paths     string
		views     int
		noBilling bool
		included  bool
	}{
		"managed":                 {usageBillingAnswer, server, 3, false, true},
		"managed and own nodes":   {usageBillingAnswer, server + "," + own, 3, false, true},
		"own edges only":          {`{"data":{"usage_bytes":0,"limits":{"publications":{"self_hosted":true}}}}`, own, 3, false, true},
		"self-hosted":             {serverfeature.MissingCode, server, 1, true, false},
		"self-hosted and own":     {serverfeature.MissingCode, server + "," + own, 3, true, false},
		"hosted, billing refused": {http.StatusForbidden, server, 3, false, false},
	} {
		reply := usageOf(t, usageCore(t, tc.billing, usage(tc.paths), nil))
		if reply.Traffic == nil || len(reply.Traffic.Views) != tc.views || reply.NoBilling != tc.noBilling || (reply.Included != nil) != tc.included ||
			reply.IncludedError != "" || !reply.Traffic.Approximate {
			t.Errorf("%s = %+v, traffic %+v", name, reply, reply.Traffic)
		}
		if !tc.included && (reply.Period != "30d" || strings.Join(reply.Periods, " ") != "24h 7d 30d") {
			t.Errorf("%s period = %q of %q", name, reply.Period, reply.Periods)
		}
	}
}

func TestUsagePeriodsAndMachine(t *testing.T) {
	day := func(ago time.Duration) string { return "start=" + time.Now().Add(-ago).UTC().Format("2006-01-02") }
	// Another period than billing: the split still counts the billing window, read beside it.
	var seen []string
	reply := usageOf(t, usageCore(t, usageBillingAnswer, usageAnswer, &seen), `{"period":"7d"}`)
	if reply.Period != "7d" || len(seen) != 3 || !strings.Contains(seen[1], day(7*24*time.Hour)) || !strings.Contains(seen[2], "start=2026-12-03") || reply.Split == nil {
		t.Fatalf("7d = %q asked %q", reply.Period, seen)
	}
	// Hours up to two days.
	if reply = usageOf(t, usageCore(t, usageBillingAnswer, usageAnswer, nil), `{"period":"24h"}`); !reply.Traffic.Hourly {
		t.Fatalf("24h = %+v", reply.Traffic)
	}
	// Without billing the billing period is not one to ask for, and /v1/billing is never called.
	seen = nil
	if reply = usageOf(t, usageCore(t, serverfeature.MissingCode, usageAnswer, &seen), `{"period":"billing"}`); reply.Period != "30d" || slices.ContainsFunc(seen, func(p string) bool { return strings.HasPrefix(p, "/v1/billing/") }) {
		t.Fatalf("billing without billing = %q asked %q", reply.Period, seen)
	}
	// No window from the server or the plan: the calendar month, under the name "month".
	if reply = usageOf(t, usageCore(t, `{"data":{"usage_bytes":1,"allowance_bytes":2}}`, usageAnswer, nil), `{"period":"billing"}`); reply.Period != "month" || reply.Periods[0] != "month" {
		t.Fatalf("no window = %q %q", reply.Period, reply.Periods)
	}
	// A machine's page: its traffic alone by resource, the same period, no included traffic.
	seen = nil
	reply = usageOf(t, usageCore(t, usageBillingAnswer, usageAnswer, &seen), `{"machine":"mch_b"}`)
	if reply.Included != nil || reply.Split != nil || len(seen) != 2 || !strings.HasSuffix(seen[1], "start=2026-12-03T00:00:00Z limit=200 machine=mch_b") {
		t.Fatalf("machine = %+v asked %q", reply.Included, seen)
	}
	rows := reply.Traffic.Views["all"].Rows
	if len(rows) != 5 || rows[0].ID != "s1" || rows[0].Name != "s1" || rows[0].Kind != "ssh" || rows[1].Name != "api" || rows[1].Kind != "tunnel" {
		t.Fatalf("resources = %+v", rows)
	}
}

func TestUsageGetKeepsWhatItCanRead(t *testing.T) {
	reply := usageOf(t, usageCore(t, usageBillingAnswer, http.StatusForbidden, nil))
	if reply.Traffic != nil || reply.TrafficError != "" || reply.Included == nil || reply.SplitFailed {
		t.Fatalf("usage forbidden = %+v", reply)
	}
	// A failure says so beside what was read.
	reply = usageOf(t, usageCore(t, usageBillingAnswer, http.StatusInternalServerError, nil))
	if reply.Traffic != nil || !strings.Contains(reply.TrafficError, "could not load your traffic") || reply.Included == nil || !reply.SplitFailed {
		t.Fatalf("usage failed = %+v", reply)
	}
	// An amount the server does not name is unknown, never zero.
	reply = usageOf(t, usageCore(t, `{"data":{"allowance_bytes":8000000000}}`, usageAnswer, nil))
	if reply.Included != nil || reply.IncludedError == "" || reply.Traffic == nil {
		t.Fatalf("no usage_bytes = %+v", reply)
	}
	if _, err := usageCore(t, http.StatusInternalServerError, http.StatusInternalServerError, nil).Call("usage.get", `{}`); err == nil {
		t.Fatal("neither read, and no error")
	}
}

// console fairUse: own edges have no limit, no included amount has no card, and more is offered from 80% used.
func TestFairUse(t *testing.T) {
	for name, tc := range map[string]struct {
		billing                       string
		shown, ownEdges, nearly, more bool
	}{
		"own edges": {`{"data":{"usage_bytes":5,"allowance_bytes":8,"limits":{"publications":{"self_hosted":true}}}}`, true, true, false, false},
		"no amount": {`{"data":{"usage_bytes":5,"allowance_bytes":null}}`, false, false, false, false},
		"under":     {`{"data":{"usage_bytes":7,"allowance_bytes":10}}`, true, false, false, false},
		"at 80%":    {`{"data":{"usage_bytes":8,"allowance_bytes":10,"can_manage":true}}`, true, false, true, true},
		"slowed":    {`{"data":{"usage_bytes":1,"allowance_bytes":10,"throttled":true}}`, true, false, true, false},
	} {
		reply := usageOf(t, usageCore(t, tc.billing, usageAnswer, nil))
		in := reply.Included
		if (in != nil) != tc.shown || reply.IncludedError != "" {
			t.Errorf("%s = %+v %q", name, in, reply.IncludedError)
		} else if in != nil && (in.OwnEdges != tc.ownEdges || in.Nearly != tc.nearly || in.CanBuy != tc.more) {
			t.Errorf("%s = %+v", name, in)
		}
	}
}

func TestUsageSeriesCoversTheWindow(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 30, 0, 0, time.UTC)
	point := api.UsagePoint{Start: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)}
	point.Download = 5
	rows := usageSeries([]api.UsagePoint{point}, sourceAll, false, now.Add(-30*24*time.Hour), now)
	if len(rows) != 31 || rows[0]["start"] != "2026-11-27T00:00:00Z" || rows[30]["otherBytes"] != int64(5) {
		t.Fatalf("30 days: %d rows from %v", len(rows), rows[0]["start"])
	}
	point.Start = now.Truncate(time.Hour)
	rows = usageSeries([]api.UsagePoint{point}, sourceAll, true, now.Add(-5*time.Hour), now)
	if len(rows) != 6 || rows[5]["otherBytes"] != int64(5) {
		t.Fatalf("by hour: %d rows", len(rows))
	}
}

func TestUsageRowsRemovedMachineAndTunnel(t *testing.T) {
	resources := []api.UsageResource{
		{Kind: "tunnel", ID: "tun_1", Name: "docs", UsageBytes: api.UsageBytes{Download: 300}},
		{Kind: "tunnel", ID: "tun_2", Name: "api", UsageBytes: api.UsageBytes{Download: 200}},
		{Kind: "route", ID: "route_aaa", Name: "route_aaa", UsageBytes: api.UsageBytes{Upload: 10, Download: 40}},
		{Kind: "route", ID: "route_bbb", Name: "", UsageBytes: api.UsageBytes{Upload: 5, Download: 5}},
		{Kind: "machine", ID: "m1", Name: "hp", MachineID: "m1", MachineName: "hp", UsageBytes: api.UsageBytes{Upload: 500}},
	}
	got := usageRows(resources, sourceAll, true)
	if len(got) != 4 || got[0]["name"] != "hp" || got[1]["name"] != "docs" || got[2]["name"] != "api" || got[3]["name"] != "" || got[3]["downBytes"] != int64(45) {
		t.Fatalf("perMachine rows = %+v", got)
	}
	perResource := usageRows(resources[2:3], sourceAll, false)
	if len(perResource) != 1 || perResource[0]["name"] != "" {
		t.Fatalf("perResource route row = %+v", perResource)
	}
}
