package dnsrecords

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/libdns/libdns"
)

// fakeZone is a company with the faults real modules have.
type fakeZone struct {
	records              []Record
	deletesSet, replaces bool // Porkbun and GoDaddy delete a whole set; a broken module replaces one when it adds
	drops                string
	fail                 error
	panics               bool
}

func (f *fakeZone) GetRecords(_ context.Context, zone string) ([]libdns.Record, error) {
	if f.panics {
		panic("no result_info")
	}
	var out []libdns.Record
	for _, r := range f.records {
		out = append(out, libdns.RR{Name: libdns.RelativeName(r.Name, zone), Type: r.Type, Data: r.Value})
	}
	return out, f.fail
}

func (f *fakeZone) AppendRecords(_ context.Context, zone string, add []libdns.Record) ([]libdns.Record, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	for _, r := range add {
		record := fromLibdns(r.RR(), zone)
		if f.replaces {
			f.records = slices.DeleteFunc(f.records, func(o Record) bool { return o.Name == record.Name && o.Type == record.Type })
		}
		f.records = append(f.records, record)
	}
	return add, nil
}

func (f *fakeZone) DeleteRecords(_ context.Context, zone string, gone []libdns.Record) ([]libdns.Record, error) {
	for _, r := range gone {
		record := fromLibdns(r.RR(), zone)
		f.records = slices.DeleteFunc(f.records, func(o Record) bool {
			return o == record || f.deletesSet && o.Name == record.Name && o.Type == record.Type || f.drops != "" && o.Name == f.drops
		})
	}
	return gone, nil
}

func account(t *testing.T, zone *fakeZone) *Account {
	wait, poll := settleWait, settlePoll
	settleWait, settlePoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { settleWait, settlePoll = wait, poll })
	return &Account{company: Company{Label: "Test"}, provider: zone, secrets: []string{"s3cret"}}
}

var owners = []Record{
	{"example.test", "A", "198.51.100.7"}, {"www.example.test", "CNAME", "example.test"}, {"example.test", "TXT", "v=spf1 -all"},
	{"example.test", "MX", "10 mail.example.test."},
}

func TestAKeyIsTriedAndNothingStays(t *testing.T) {
	for name, zone := range map[string]*fakeZone{"exact": {}, "deletes the whole set": {deletesSet: true}} {
		zone.records = slices.Clone(owners)
		if err := account(t, zone).TestKey(t.Context(), "example.test", "boat.example.test"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(zone.records) != len(owners) {
			t.Errorf("%s: left %v", name, zone.records)
		}
	}
}

func TestAKeyThatCannotDoTheWorkIsRefused(t *testing.T) {
	broken := &fakeZone{records: slices.Clone(owners), replaces: true}
	if err := account(t, broken).TestKey(t.Context(), "example.test", "example.test"); err == nil || len(broken.records) != len(owners) {
		t.Errorf("a module that replaces records passed: %v, left %v", err, broken.records)
	}
	loses := &fakeZone{records: slices.Clone(owners), drops: "www.example.test"}
	if err := account(t, loses).TestKey(t.Context(), "example.test", "example.test"); !errors.Is(err, ErrLosesRecords) {
		t.Errorf("err = %v, want ErrLosesRecords", err)
	}
	if !slices.Contains(loses.records, owners[1]) {
		t.Error("the owner's record was not put back")
	}
	refused := account(t, &fakeZone{fail: errors.New(`Get "https://api.example.test/?key=s3cret": 403`)}).TestKey(t.Context(), "example.test", "example.test")
	if refused == nil || strings.Contains(refused.Error(), "s3cret") {
		t.Errorf("err = %v", refused)
	}
	if err := account(t, &fakeZone{panics: true}).TestKey(t.Context(), "example.test", "example.test"); err == nil {
		t.Error("a panic of a module passed as a good key")
	}
}

func TestDeletingKeepsTheOtherRecordsOfTheName(t *testing.T) {
	zone := &fakeZone{deletesSet: true, records: []Record{{"_acme-challenge.example.test", "TXT", "mine"}, {"_acme-challenge.example.test", "TXT", `"theirs"`}}}
	a := account(t, zone)
	if err := a.Delete(t.Context(), "example.test", Record{"_ACME-challenge.example.test.", "TXT", "mine"}); err != nil {
		t.Fatal(err)
	}
	if len(zone.records) != 1 || zone.records[0].Value != "theirs" {
		t.Fatalf("records = %v", zone.records)
	}
	for _, outside := range []Record{{"example.com", "A", "198.51.100.1"}, {"badexample.test", "A", "198.51.100.1"}, {"x.example.test", "A", "::1"}, {"x.example.test", "NS", "a.test"}, {"x.example.test", "TXT", "a\"b"}} {
		if a.Add(t.Context(), "example.test", outside) == nil {
			t.Errorf("%v was added", outside)
		}
	}
}

func TestOpenNamesWhatIsMissing(t *testing.T) {
	names := map[string]bool{}
	for _, c := range Companies() {
		settings := map[string]string{}
		for _, f := range c.Fields {
			if f.Label == "" || strings.ToLower(f.Name) != f.Name || strings.Contains(f.Name, "-") {
				t.Errorf("%s: field %+v", c.Name, f)
			}
			settings[f.Name] = "1"
		}
		if names[c.Name] || c.Label == "" || len(c.Fields) == 0 {
			t.Errorf("company %+v", c)
		}
		names[c.Name] = true
		if _, err := Open(c.Name, settings, nil); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
		if _, err := Open(c.Name, nil, nil); !errors.Is(err, ErrSettings) {
			t.Errorf("%s without a key: %v", c.Name, err)
		}
	}
	if _, err := Open("cloudflare", map[string]string{"api_token": "1", "typo": "1"}, nil); !errors.Is(err, ErrSettings) {
		t.Errorf("an unknown setting: %v", err)
	}
	if _, err := Open("nobody", nil, nil); !errors.Is(err, ErrUnknownCompany) {
		t.Errorf("an unknown company: %v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCloudflareListsOneName(t *testing.T) {
	var asked string
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"success":true,"result":[{"id":"z","name":"example.test"}]}`
		if strings.HasSuffix(r.URL.Path, "/dns_records") {
			asked = r.URL.Query().Get("name")
			body = `{"success":true,"result":[{"id":"1","type":"A","name":"x.example.test","content":"198.51.100.1"}],"result_info":{"page":1,"per_page":100,"total_count":1}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: readCloser{strings.NewReader(body)}}, nil
	})}
	a, err := Open("cloudflare", map[string]string{"api_token": "1"}, client)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.List(t.Context(), "example.test", "X.example.test")
	if err != nil || asked != "x.example.test" || !slices.Equal(got, []Record{{"x.example.test", "A", "198.51.100.1"}}) {
		t.Fatalf("asked %q, got %v, %v", asked, got, err)
	}
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

func TestTheZoneAndItsCompanyAreFound(t *testing.T) {
	served := map[string][]*net.NS{"example.co.uk.": {{Host: "Ada.NS.Cloudflare.com."}}}
	lookup := func(_ context.Context, name string) ([]*net.NS, error) {
		if name == "slow.test." {
			return nil, &net.DNSError{IsTimeout: true}
		}
		if ns := served[name]; ns != nil {
			return ns, nil
		}
		return nil, &net.DNSError{IsNotFound: true}
	}
	zone, servers, err := Zone(t.Context(), lookup, "*.Preview.boat.example.co.uk.")
	if company, ok := Find(servers); err != nil || zone != "example.co.uk" || !ok || company.Name != "cloudflare" {
		t.Errorf("zone %q at %q, %v", zone, company.Name, err)
	}
	if _, _, err := Zone(t.Context(), lookup, "nobody.co.uk"); !errors.Is(err, ErrNoZone) {
		t.Errorf("err = %v, want ErrNoZone", err)
	}
	if _, _, err := Zone(t.Context(), lookup, "x.slow.test"); err == nil || errors.Is(err, ErrNoZone) {
		t.Errorf("a timeout counted as an answer: %v", err)
	}
	if company, _ := Find([]string{"ns-12.awsdns-34.co.uk"}); company.Name != "route53" {
		t.Errorf("got %q", company.Name)
	}
	if company, ok := Find([]string{"ns1.notcloudflare.com"}); ok {
		t.Errorf("got %q", company.Name)
	}
	if _, err := json.Marshal(Companies()); err != nil {
		t.Error(err)
	}
}
