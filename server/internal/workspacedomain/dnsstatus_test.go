package workspacedomain

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

func TestApplyStatus(t *testing.T) {
	const host = "example.test"
	checked := dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	records := func(apex bool, targets ...string) []Record {
		out := []Record{{Name: "_acme-challenge." + host, Type: "CNAME", Value: "c.challenge.test", Purpose: "verification", Required: true}}
		for _, p := range []string{"routing", "apex_routing"} {
			for _, target := range targets {
				name, typ := "*."+host, "A"
				if p == "apex_routing" {
					name = host
				}
				if strings.Contains(target, ":") {
					typ = "AAAA"
				}
				if target[0] > '9' {
					typ = "CNAME"
				}
				out = append(out, Record{Name: name, Type: typ, Value: target, Purpose: p, Required: p == "routing" || apex})
			}
		}
		return out
	}
	verif := "_acme-challenge." + host + " CNAME c.challenge.test"
	probe := "*." + host + " A "
	for _, tc := range []struct {
		name     string
		row      dbsqlc.WorkspaceDomain
		apex     bool
		targets  []string
		observed []string
		want     []string
		health   string
	}{
		{"healthy two targets", checked, false, []string{"192.0.2.1", "192.0.2.2"}, []string{verif, probe + "192.0.2.2", probe + "192.0.2.1"},
			[]string{RecordVerified, RecordVerified, RecordVerified, RecordNotChecked, RecordNotChecked}, HealthHealthy},
		{"one target missing", checked, false, []string{"192.0.2.1", "192.0.2.2"}, []string{verif, probe + "192.0.2.1"},
			[]string{RecordVerified, RecordVerified, RecordMissing, RecordNotChecked, RecordNotChecked}, HealthMissing},
		{"wrong address outranks missing", checked, false, []string{"192.0.2.1", "192.0.2.2"}, []string{verif, probe + "203.0.113.9"},
			[]string{RecordVerified, RecordWrongAddress, RecordWrongAddress, RecordNotChecked, RecordNotChecked}, HealthWrongAddress},
		{"none found", checked, false, []string{"192.0.2.1"}, []string{verif, probe + observedNone},
			[]string{RecordVerified, RecordMissing, RecordNotChecked}, HealthMissing},
		{"resolver failure is pending", checked, false, []string{"192.0.2.1"}, []string{verif, probe + observedUnavailable},
			[]string{RecordVerified, RecordPending, RecordNotChecked}, HealthChecking},
		{"not looked up is pending", checked, false, []string{"192.0.2.1"}, []string{verif},
			[]string{RecordVerified, RecordPending, RecordNotChecked}, HealthChecking},
		{"cname target", checked, false, []string{"d-1.edge.test"}, []string{verif, "*." + host + " CNAME D-1.Edge.Test."},
			[]string{RecordVerified, RecordVerified, RecordNotChecked}, HealthHealthy},
		{"apex used and missing", checked, true, []string{"192.0.2.1"}, []string{verif, probe + "192.0.2.1", host + " A " + observedNone},
			[]string{RecordVerified, RecordVerified, RecordMissing}, HealthMissing},
		{"apex used and verified", checked, true, []string{"192.0.2.1"}, []string{verif, probe + "192.0.2.1", host + " A 192.0.2.1"},
			[]string{RecordVerified, RecordVerified, RecordVerified}, HealthHealthy},
		{"dual stack: AAAA failure leaves A checked", checked, false, []string{"192.0.2.1", "2001:db8::1"}, []string{verif, probe + "203.0.113.9", "*." + host + " AAAA " + observedUnavailable},
			[]string{RecordVerified, RecordWrongAddress, RecordPending, RecordNotChecked, RecordNotChecked}, HealthWrongAddress},
		{"malformed and unknown lines ignored", checked, false, []string{"192.0.2.1"}, []string{verif, "*." + host + " BOGUS (none)", "garbage"},
			[]string{RecordVerified, RecordPending, RecordNotChecked}, HealthChecking},
		{"verification wrong", dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: checked.DnsLastCheckedAt, DnsFailureCode: sql.NullString{String: "wrong_record", Valid: true}}, false, nil,
			[]string{"_acme-challenge." + host + " CNAME elsewhere.test"}, []string{RecordWrongAddress}, HealthWrongAddress},
		{"verification missing", dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: checked.DnsLastCheckedAt, DnsFailureCode: sql.NullString{String: "dns_not_found", Valid: true}}, false, nil,
			nil, []string{RecordMissing}, HealthMissing},
		{"verification resolver failure", dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: checked.DnsLastCheckedAt, DnsFailureCode: sql.NullString{String: "dns_unavailable", Valid: true}}, false, nil,
			nil, []string{RecordPending}, HealthChecking},
		{"never checked", dbsqlc.WorkspaceDomain{Hostname: host}, false, nil, nil, []string{RecordPending}, HealthChecking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recs := records(tc.apex, tc.targets...)
			health := applyStatus(tc.row, recs, tc.observed, nil)
			var got []string
			for _, r := range recs {
				got = append(got, r.Status)
				if r.ObservedValues == nil {
					t.Fatalf("%s observed_values is nil", r.Name)
				}
			}
			if !reflect.DeepEqual(got, tc.want) || health != tc.health {
				t.Fatalf("statuses %v health %s, want %v %s", got, health, tc.want, tc.health)
			}
		})
	}
}

func TestObserveRoutingSkipsUnusedApexAndBoundsValues(t *testing.T) {
	const host = "example.test"
	for _, apex := range []bool{false, true} {
		var asked []string
		lookup := func(_ context.Context, name string, qtype uint16) ([]string, error) {
			asked = append(asked, name+" "+dns.TypeToString[qtype])
			if name == host {
				return nil, errors.New("timeout")
			}
			return make([]string, 40), nil
		}
		recs := []Record{
			{Name: "_acme-challenge." + host, Type: "CNAME", Purpose: "verification", Required: true},
			{Name: "*." + host, Type: "A", Value: "192.0.2.1", Purpose: "routing", Required: true},
			{Name: "*." + host, Type: "A", Value: "192.0.2.2", Purpose: "routing", Required: true},
			{Name: host, Type: "A", Value: "192.0.2.1", Purpose: "apex_routing", Required: apex},
		}
		got := observeRouting(context.Background(), lookup, lookup, recs)
		if len(asked) == 0 || !strings.HasPrefix(asked[0], "_pb-probe-") || !strings.HasSuffix(asked[0], "."+host+" A") {
			t.Fatalf("wildcard probe = %v", asked)
		}
		asked[0] = "probe"
		want := []string{"probe"}
		wantLines := maxObservedValues
		if apex {
			want, wantLines = append(want, host+" A"), wantLines+1
		}
		if !reflect.DeepEqual(asked, want) || len(got) != wantLines {
			t.Fatalf("apex=%v asked %v, %d lines, want %v %d", apex, asked, len(got), want, wantLines)
		}
		if apex && got[len(got)-1] != host+" A "+observedUnavailable {
			t.Fatalf("apex resolver failure stored as %q", got[len(got)-1])
		}
	}
}

// Each state of a root name, by what DNS answers alone, with its line.
func TestApplyStatusANAME(t *testing.T) {
	const host = "example.test"
	row := dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	const add, connected, plain = "Add it as ALIAS, ANAME or flattened CNAME.", "example.test is connected.", "has a plain CNAME at its root"
	const remove, silent = "remove any A or AAAA record", "Nothing is wrong on your side"
	ours, ours6 := "edge.test A 192.0.2.1", "edge.test AAAA 2001:db8::1"
	cname := host + " CNAME edge.test"
	for _, tc := range []struct {
		observed []string
		unused   bool
		want     string
		note     string
	}{
		{nil, false, RecordPending, add},
		{nil, true, RecordNotChecked, add},
		{[]string{host + " A 192.0.2.1", ours}, false, RecordVerified, connected},
		{[]string{host + " A 192.0.2.1", ours}, true, RecordVerified, connected},
		{[]string{host + " A 203.0.113.9", ours}, false, RecordWrongAddress, remove},
		{[]string{host + " A 203.0.113.9", ours}, true, RecordNotChecked, add},
		{[]string{host + " A (none)", ours}, false, RecordMissing, add},
		{[]string{host + " A (none)", ours}, true, RecordNotChecked, add},
		{[]string{cname, host + " A 192.0.2.1", ours}, false, RecordRootCNAME, plain},
		{[]string{cname, host + " A 192.0.2.1", ours}, true, RecordRootCNAME, plain},
		{[]string{host + " CNAME other.test", host + " A 203.0.113.9", ours}, false, RecordWrongAddress, "DNS returns other.test"},
		{[]string{host + " CNAME other.test", host + " A (none)", ours}, false, RecordWrongAddress, "DNS returns other.test"},
		{[]string{host + " A (unavailable)", ours}, false, RecordPending, silent},
		{[]string{host + " CNAME (unavailable)", host + " A 192.0.2.1", ours}, false, RecordPending, silent},
		{[]string{host + " A 192.0.2.1", "edge.test A (unavailable)"}, false, RecordPending, silent},
		{[]string{host + " A (unavailable)", ours}, true, RecordNotChecked, add},
		{[]string{host + " A 192.0.2.1", host + " AAAA 2001:db8::1", ours, ours6}, false, RecordVerified, connected},
		{[]string{host + " A 192.0.2.1", host + " AAAA (none)", ours, ours6}, false, RecordVerified, connected},
		{[]string{host + " A 192.0.2.1", host + " AAAA 2001:db8::9", ours, ours6}, false, RecordWrongAddress, remove},
		{[]string{host + " A 192.0.2.1", host + " AAAA 2001:db8::9", ours, "edge.test AAAA (none)"}, false, RecordWrongAddress, remove},
		{[]string{host + " A 192.0.2.1", host + " AAAA 2001:db8::9", ours, "edge.test AAAA (unavailable)"}, false, RecordVerified, connected},
		{[]string{host + " A (none)", host + " AAAA 2001:db8::1", ours, ours6}, false, RecordMissing, add},
		// An edge of ours that the target no longer names: the provider's ALIAS still has its addresses.
		{[]string{host + " A 192.0.2.7", host + " AAAA 2001:db8::7", ours, ours6}, false, RecordVerified, connected},
		{[]string{host + " A 192.0.2.7", host + " A 203.0.113.9", ours}, false, RecordWrongAddress, remove},
	} {
		recs := []Record{{Name: host, Type: "ANAME", Value: "edge.test", Purpose: "apex_routing", Required: !tc.unused}}
		applyStatus(row, recs, tc.observed, []string{"192.0.2.7", "2001:db8::7"})
		if recs[0].Status != tc.want || !strings.Contains(recs[0].ApexNote, tc.note) {
			t.Errorf("unused %v, %v: status %s %q, want %s %q", tc.unused, tc.observed, recs[0].Status, recs[0].ApexNote, tc.want, tc.note)
		}
	}
}

// A root name is asked at its own name servers; only a literal CNAME there is followed by the resolvers.
func TestObserveRootName(t *testing.T) {
	for _, literal := range []bool{false, true} {
		recs := []Record{{Name: "example.test", Type: "ANAME", Value: "edge.test", Purpose: "apex_routing"}}
		answers := func(a string) DNSLookup {
			return func(_ context.Context, name string, qtype uint16) ([]string, error) {
				switch {
				case qtype == dns.TypeA && name == "edge.test":
					return []string{"192.0.2.1"}, nil
				case qtype == dns.TypeA:
					return []string{a}, nil
				case qtype == dns.TypeCNAME && literal:
					return []string{"edge.test"}, nil
				}
				return nil, nil
			}
		}
		lines := observeRouting(context.Background(), answers("192.0.2.1"), answers("192.0.2.2"), recs)
		want := "example.test A 192.0.2.2"
		if literal {
			want = "example.test A 192.0.2.1"
		}
		if !slices.Contains(lines, want) {
			t.Errorf("literal %v: %v lacks %q", literal, lines, want)
		}
	}
}

// The record of a region of the workspace's own edges is looked up and has a status, but the domain is healthy without it. A lookup that
// fails keeps the last answer: tunnel addresses follow it.
func TestRegionRecordsNeverMakeADomainUnhealthy(t *testing.T) {
	const host, region, target = "example.test", "eu.example.test", "own-eu-1a2b3c4d.tunnels.example.test"
	row := dbsqlc.WorkspaceDomain{Hostname: host, OwnershipState: "verified", DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	for answer, want := range map[string]string{target: RecordVerified, "": RecordMissing, "other.example.net": RecordWrongAddress, "fails": RecordPending, "fails after " + target: RecordVerified} {
		recs := []Record{{Name: "*." + host, Type: "A", Value: "192.0.2.1", Purpose: "routing", Required: true}, {Name: region, Type: "CNAME", Value: target, Purpose: regionRouting}}
		lookup := func(_ context.Context, name string, _ uint16) ([]string, error) {
			switch {
			case name != region:
				return []string{"192.0.2.1"}, nil
			case strings.HasPrefix(answer, "fails"):
				return nil, errors.New("timeout")
			case answer == "":
				return nil, nil
			}
			return []string{answer}, nil
		}
		lines := observeRouting(context.Background(), lookup, lookup, recs)
		var before []string
		if strings.HasSuffix(answer, "after "+target) {
			before = []string{region + " CNAME " + target}
		}
		if health := applyStatus(row, recs, keepRegions(lines, before, recs), nil); recs[1].Status != want || health != HealthHealthy {
			t.Errorf("DNS answers %q: %s with the domain %s, want %s and healthy", answer, recs[1].Status, health, want)
		}
	}
}

func TestCloudflareProxyDetected(t *testing.T) {
	const host = "example.test"
	row := dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	for _, tc := range []struct {
		name     string
		record   Record
		qtype    uint16
		answer   string
		wantNote bool
	}{
		{"proxied wildcard CNAME IPv4", Record{Name: "*." + host, Type: "CNAME", Value: "edge.test", Purpose: "routing", Required: true}, dns.TypeA, "104.21.1.2", true},
		{"proxied wildcard CNAME IPv6", Record{Name: "*." + host, Type: "CNAME", Value: "edge.test", Purpose: "routing", Required: true}, dns.TypeAAAA, "2606:4700:3030::6815:102", true},
		{"proxied private access A", Record{Name: "*." + host, Type: "A", Value: "127.100.0.1", Purpose: privateRouting, Required: true}, dns.TypeA, "172.67.10.20", true},
		{"proxied private access AAAA", Record{Name: "*." + host, Type: "A", Value: "127.100.0.1", Purpose: privateRouting, Required: true}, dns.TypeAAAA, "2a06:98c1::1", true},
		{"non-cloudflare private access A", Record{Name: "*." + host, Type: "A", Value: "127.100.0.1", Purpose: privateRouting, Required: true}, dns.TypeA, "203.0.113.9", false},
		{"proxied root ANAME IPv4", Record{Name: host, Type: "ANAME", Value: "edge.test", Purpose: "apex_routing", Required: true}, dns.TypeA, "104.24.5.6", true},
		{"proxied root ANAME IPv6", Record{Name: host, Type: "ANAME", Value: "edge.test", Purpose: "apex_routing", Required: true}, dns.TypeAAAA, "2400:cb00:2048::1", true},
		{"unused root ANAME ignores cloudflare IP", Record{Name: host, Type: "ANAME", Value: "edge.test", Purpose: "apex_routing", Required: false}, dns.TypeA, "104.24.5.6", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(_ context.Context, name string, qtype uint16) ([]string, error) {
				if name == "edge.test" && qtype == dns.TypeA {
					return []string{"192.0.2.1"}, nil
				}
				if name != "edge.test" && qtype == tc.qtype {
					return []string{tc.answer}, nil
				}
				return nil, nil
			}
			recs := []Record{tc.record}
			lines := observeRouting(context.Background(), lookup, lookup, recs)
			applyStatus(row, recs, lines, nil)
			if tc.record.Type == "ANAME" {
				if !tc.record.Required {
					if recs[0].Status != RecordNotChecked {
						t.Fatalf("unused root status = %s, want %s", recs[0].Status, RecordNotChecked)
					}
					return
				}
				if recs[0].Status != RecordWrongAddress || (recs[0].ApexNote == cloudflareProxyNote) != tc.wantNote {
					t.Fatalf("root status = %s apex_note = %q, want proxy=%v", recs[0].Status, recs[0].ApexNote, tc.wantNote)
				}
				return
			}
			if recs[0].Status != RecordWrongAddress || (recs[0].Note == cloudflareProxyNote) != tc.wantNote {
				t.Fatalf("status = %s note = %q observed = %v, want proxy=%v", recs[0].Status, recs[0].Note, recs[0].ObservedValues, tc.wantNote)
			}
		})
	}
	t.Run("unavailable CNAME skips A and AAAA lookup", func(t *testing.T) {
		var asked []uint16
		lookup := func(_ context.Context, _ string, qtype uint16) ([]string, error) {
			asked = append(asked, qtype)
			return nil, errors.New("timeout")
		}
		recs := []Record{{Name: "*." + host, Type: "CNAME", Value: "edge.test", Purpose: "routing", Required: true}}
		lines := observeRouting(context.Background(), lookup, lookup, recs)
		applyStatus(row, recs, lines, nil)
		if !reflect.DeepEqual(asked, []uint16{dns.TypeCNAME}) || recs[0].Status != RecordPending {
			t.Fatalf("asked %v status %s, want [CNAME] pending", asked, recs[0].Status)
		}
	})
}

// A root that already points at us and also keeps an address at Cloudflare needs that address removed, not un-proxied.
func TestExtraCloudflareAddressAtAConnectedRootIsToBeRemoved(t *testing.T) {
	const host = "example.test"
	row := dbsqlc.WorkspaceDomain{Hostname: host, DnsLastCheckedAt: sql.NullTime{Time: time.Now(), Valid: true}}
	lookup := func(_ context.Context, name string, qtype uint16) ([]string, error) {
		if qtype != dns.TypeA {
			return nil, nil
		}
		if name == "edge.test" {
			return []string{"192.0.2.1"}, nil
		}
		return []string{"192.0.2.1", "104.24.5.6"}, nil
	}
	recs := []Record{{Name: host, Type: "ANAME", Value: "edge.test", Purpose: "apex_routing", Required: true}}
	applyStatus(row, recs, observeRouting(context.Background(), lookup, lookup, recs), nil)
	if recs[0].Status != RecordWrongAddress || !strings.Contains(recs[0].ApexNote, "remove any A or AAAA record") {
		t.Fatalf("status = %s note = %q", recs[0].Status, recs[0].ApexNote)
	}
}
