//go:build linux

package mobile

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

const usageBillingAnswer = `{"data":{"usage_bytes":1328000000,"allowance_bytes":8000000000,"topup_bytes_purchased":1000000000,
"throttled":false,"throttle_mbit":1,"allowance_period_start":"2026-12-03T00:00:00Z","allowance_period_end":"2027-01-03T00:00:00Z",
"limits":{"publications":{"used":1,"limit":5}}}}`

// Days 4 and 6 of the period (none on the 5th), machines in two resources each, and one resource on no machine.
const usageAnswer = `{"data":{"totals":{"upload_bytes":400,"download_bytes":600,"by_path":[
{"mode":"direct","hosting":"none","upload_bytes":100,"download_bytes":200},
{"mode":"relay","hosting":"managed","upload_bytes":100,"download_bytes":100},
{"mode":"relay","hosting":"self_hosted","upload_bytes":50,"download_bytes":50},
{"mode":"edge","hosting":"managed","upload_bytes":100,"download_bytes":200}]},
"series":[
{"start":"2026-12-06T00:00:00Z","upload_bytes":10,"download_bytes":20,"by_path":[{"mode":"edge","hosting":"managed","upload_bytes":10,"download_bytes":20}]},
{"start":"2026-12-04T00:00:00Z","upload_bytes":1,"download_bytes":2,"by_path":[{"mode":"direct","hosting":"none","upload_bytes":1,"download_bytes":2}]}],
"resources":[
{"machine_id":"mch_b","machine_name":"nas","upload_bytes":10,"download_bytes":10},
{"machine_id":"mch_a","machine_name":"homelab","upload_bytes":100,"download_bytes":100},
{"machine_id":"mch_b","machine_name":"nas","upload_bytes":200,"download_bytes":200},
{"machine_id":"","machine_name":"","upload_bytes":900,"download_bytes":900},
{"machine_id":"mch_idle","machine_name":"idle","upload_bytes":0,"download_bytes":0}]}}`

type usageReply struct {
	Workspace     string `json:"workspace"`
	IncludedError string `json:"includedError"`
	TrafficError  string `json:"trafficError"`
	Included      *struct {
		UsedBytes   int64  `json:"usedBytes"`
		AmountBytes *int64 `json:"amountBytes"`
		OwnEdges    bool   `json:"ownEdges"`
		ResetsAt    string `json:"resetsAt"`
	} `json:"included"`
	Traffic *struct {
		Period           string `json:"period"`
		TotalBytes       int64  `json:"totalBytes"`
		DirectBytes      int64  `json:"directBytes"`
		RelayBytes       int64  `json:"relayBytes"`
		EdgeBytes        int64  `json:"edgeBytes"`
		HostedRelayBytes int64  `json:"hostedRelayBytes"`
		HostedEdgeBytes  int64  `json:"hostedEdgeBytes"`
		Hourly           bool   `json:"hourly"`
		Series           []struct {
			Start     string `json:"start"`
			EdgeBytes int64  `json:"edgeBytes"`
		} `json:"series"`
		Machines []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Bytes int64  `json:"bytes"`
		} `json:"machines"`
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
		case strings.HasPrefix(r.URL.Path, "/v1/billing/workspaces/"):
			if seen != nil {
				*seen = append(*seen, r.URL.Path)
			}
			answer(w, billing)
		case r.URL.Path == "/v1/usage":
			if seen != nil {
				q := r.URL.Query()
				*seen = append(*seen, "workspace="+q.Get("workspace")+" start="+q.Get("start")+" limit="+q.Get("limit"))
			}
			answer(w, usage)
		default:
			refuse(w, http.StatusNotFound, "not_found")
		}
	})
	return c
}

func usageOf(t *testing.T, c *Core) usageReply {
	t.Helper()
	out, err := c.Call("usage.get", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var reply usageReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestUsageGetSumsAsTheConsoleDoes(t *testing.T) {
	var seen []string
	reply := usageOf(t, usageCore(t, usageBillingAnswer, usageAnswer, &seen))
	want := []string{"/v1/billing/workspaces/personal", "workspace=personal start=2026-12-03T00:00:00Z limit=200"}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("asked %q, want %q", seen, want)
	}
	in := reply.Included
	if in == nil || in.UsedBytes != 1328000000 || in.AmountBytes == nil || *in.AmountBytes != 9000000000 || in.OwnEdges || in.ResetsAt != "2027-01-03T00:00:00Z" {
		t.Fatalf("included = %+v", in)
	}
	tr := reply.Traffic
	if tr == nil || tr.Period != "billing" || tr.TotalBytes != 1000 || tr.DirectBytes != 300 || tr.RelayBytes != 300 || tr.EdgeBytes != 300 {
		t.Fatalf("traffic = %+v", tr)
	}
	if tr.HostedRelayBytes != 200 || tr.HostedEdgeBytes != 300 {
		t.Fatalf("hosted split = %d, %d", tr.HostedRelayBytes, tr.HostedEdgeBytes)
	}
	// The day without traffic is there, empty, between the two with some.
	if tr.Hourly || len(tr.Series) != 3 || tr.Series[1].Start != "2026-12-05T00:00:00Z" || tr.Series[1].EdgeBytes != 0 || tr.Series[2].EdgeBytes != 30 {
		t.Fatalf("series = %+v, hourly %v", tr.Series, tr.Hourly)
	}
	// By what they carried, a machine's resources together; traffic on no machine and idle machines are not rows.
	if len(tr.Machines) != 2 || tr.Machines[0].ID != "mch_b" || tr.Machines[0].Bytes != 420 || tr.Machines[1].Name != "homelab" {
		t.Fatalf("machines = %+v", tr.Machines)
	}
}

func TestUsageGetKeepsWhatItCanRead(t *testing.T) {
	// Not allowed to see billing: no card and no error, and the traffic is the last 30 days.
	var seen []string
	reply := usageOf(t, usageCore(t, http.StatusForbidden, usageAnswer, &seen))
	if reply.Included != nil || reply.IncludedError != "" || reply.Traffic == nil || reply.Traffic.Period != "30d" {
		t.Fatalf("billing forbidden = %+v", reply)
	}
	since := time.Now().Add(-30 * 24 * time.Hour).UTC().Format("2006-01-02")
	if !strings.Contains(strings.Join(seen, "|"), "start="+since) {
		t.Fatalf("asked %q, want the last 30 days", seen)
	}
	// A server without billing: the traffic alone, no card and no error.
	reply = usageOf(t, usageCore(t, serverfeature.MissingCode, usageAnswer, nil))
	if reply.Included != nil || reply.IncludedError != "" || reply.Traffic == nil || reply.Traffic.Period != "30d" {
		t.Fatalf("no billing on this server = %+v", reply)
	}
	reply = usageOf(t, usageCore(t, usageBillingAnswer, http.StatusForbidden, nil))
	if reply.Traffic != nil || reply.TrafficError != "" || reply.Included == nil {
		t.Fatalf("usage forbidden = %+v", reply)
	}
	// A failure says so beside what was read.
	reply = usageOf(t, usageCore(t, usageBillingAnswer, http.StatusInternalServerError, nil))
	if reply.Traffic != nil || !strings.Contains(reply.TrafficError, "could not load your traffic") || reply.Included == nil {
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

func TestIncludedTrafficOnOwnEdgesAndWithoutAnAmount(t *testing.T) {
	for name, billing := range map[string]string{
		"own edges": `{"data":{"usage_bytes":5,"allowance_bytes":8,"limits":{"publications":{"self_hosted":true}}}}`,
		"no amount": `{"data":{"usage_bytes":5,"allowance_bytes":null}}`,
	} {
		in := usageOf(t, usageCore(t, billing, usageAnswer, nil)).Included
		if in == nil || in.UsedBytes != 5 || in.AmountBytes != nil || in.OwnEdges != (name == "own edges") {
			t.Errorf("%s = %+v", name, in)
		}
	}
}

// A server without billing shows the traffic and says nothing about an included amount.
func TestUsageWithoutBillingSaysNothingAboutIt(t *testing.T) {
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/usage" {
			_, _ = io.WriteString(w, usageAnswer)
			return
		}
		refuse(w, http.StatusNotFound, "not_on_this_server")
	})
	if reply := usageOf(t, c); reply.Included != nil || reply.IncludedError != "" || reply.Traffic == nil {
		t.Fatalf("no billing = %+v", reply)
	}
}
