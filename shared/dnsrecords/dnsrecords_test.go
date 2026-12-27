package dnsrecords

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libdns/libdns"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
)

// fakeZone is a company with the faults real modules have.
type fakeZone struct {
	records              []Record
	deletesSet, replaces bool // Porkbun and GoDaddy delete a whole set; a broken module replaces one when it adds
	fail                 error
	failDelete, failAdd  error // after the deletion was done; before an addition
	panics               bool
	deletions            int
}

// zoneLock: a call whose time is over goes on beside the next one (Account.call), as in the real modules, which lock too.
var zoneLock sync.Mutex

func (f *fakeZone) GetRecords(_ context.Context, zone string) ([]libdns.Record, error) {
	zoneLock.Lock()
	defer zoneLock.Unlock()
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
	zoneLock.Lock()
	defer zoneLock.Unlock()
	if err := errors.Join(f.fail, f.failAdd); err != nil {
		return nil, err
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
	zoneLock.Lock()
	defer zoneLock.Unlock()
	f.deletions++
	for _, r := range gone {
		record := fromLibdns(r.RR(), zone)
		f.records = slices.DeleteFunc(f.records, func(o Record) bool {
			return o == record || f.deletesSet && o.Name == record.Name && o.Type == record.Type
		})
	}
	return gone, f.failDelete
}

func account(t *testing.T, zone *fakeZone) *Account {
	wait, poll := settleWait, settlePoll
	settleWait, settlePoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { settleWait, settlePoll = wait, poll })
	return &Account{company: Company{Label: "Test"}, provider: zone}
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
	refused := &fakeZone{records: slices.Clone(owners), failAdd: errors.New("403")}
	if err := account(t, refused).TestKey(t.Context(), "example.test", "example.test"); err == nil || len(refused.records) != len(owners) {
		t.Errorf("a key that may only read passed: %v, left %v", err, refused.records)
	}
	if err := account(t, &fakeZone{panics: true}).TestKey(t.Context(), "example.test", "example.test"); err == nil {
		t.Error("a panic of a module passed as a good key")
	}
}

func TestAFailureSaysWhatTheStatusOrTheNetworkMeans(t *testing.T) {
	for want, err := range map[string]error{
		"the key was refused":     statusError(403),
		"(HTTP status 429)":       statusError(429),
		"it could not be reached": &url.Error{Op: "Get", URL: "https://api.example.test/", Err: io.EOF},
		"check the key and what":  errors.New("no"),
	} {
		_, got := account(t, &fakeZone{fail: err}).List(t.Context(), "example.test", "example.test")
		if got == nil || !strings.Contains(got.Error(), want) {
			t.Errorf("no %q in %v", want, got)
		}
	}
}

const challengeName = "_acme-challenge.example.test"

func TestDeletingKeepsTheOtherRecordsOfTheName(t *testing.T) {
	mine, needed, theirs := Record{challengeName, "TXT", "mine"}, Record{challengeName, "TXT", "needed"}, Record{challengeName, "TXT", "theirs"}
	gone, refused := errors.New("404 not found"), errors.New("429 slow down")
	for name, test := range map[string]struct {
		zone     fakeZone
		company  Company
		want     []Record
		err      error
		mustFail bool
	}{
		"ours come back":                      {zone: fakeZone{deletesSet: true, records: []Record{mine, needed}}, want: []Record{needed}},
		"one removed by hand does not":        {zone: fakeZone{deletesSet: true, records: []Record{mine}}},
		"somebody else's":                     {zone: fakeZone{deletesSet: true, records: []Record{mine, needed, theirs}}, want: []Record{mine, needed, theirs}, err: ErrOthersRecords},
		"somebody else's at an exact company": {zone: fakeZone{records: []Record{mine, theirs}}, company: Company{ExactDelete: true}, want: []Record{theirs}},
		"another type is nobody's concern":    {zone: fakeZone{deletesSet: true, records: []Record{mine, {challengeName, "A", "198.51.100.7"}}}, want: []Record{{challengeName, "A", "198.51.100.7"}}},
		"done, but the answer was an error":   {zone: fakeZone{deletesSet: true, records: []Record{mine, needed}, failDelete: gone}, want: []Record{needed}},
		"stopped halfway":                     {zone: fakeZone{deletesSet: true, records: []Record{mine, needed}, failAdd: refused}, mustFail: true},
	} {
		a := account(t, &test.zone)
		a.company.ExactDelete = test.company.ExactDelete
		err := a.Delete(t.Context(), "example.test", Record{"_ACME-challenge.example.test.", "TXT", "mine"}, []Record{needed})
		if test.err != nil && !errors.Is(err, test.err) || (err != nil) != (test.mustFail || test.err != nil) || !slices.Equal(test.zone.records, test.want) {
			t.Errorf("%s: %v, left %v", name, err, test.zone.records)
		}
	}
	unlisted := &fakeZone{deletesSet: true, records: []Record{needed}}
	if err := account(t, unlisted).Delete(t.Context(), "example.test", mine, []Record{needed}); err != nil || unlisted.deletions != 0 {
		t.Errorf("a record that is not listed: %v, %d deletions", err, unlisted.deletions)
	}
	a := account(t, &fakeZone{})
	for _, outside := range []Record{{"example.com", "A", "198.51.100.1"}, {"badexample.test", "A", "198.51.100.1"}, {"x.example.test", "A", "::1"}, {"x.example.test", "NS", "a.test"}, {"x.example.test", "TXT", "a\"b"}} {
		if a.Add(t.Context(), "example.test", outside) == nil {
			t.Errorf("%v was added", outside)
		}
	}
}

type refusal struct{ text string }

func (r *refusal) Error() string     { return r.text }
func (*refusal) HTTPStatusCode() int { return http.StatusForbidden }

// A module's own text never leaves the package: it may hold the key in any spelling.
func TestFailuresAreInOurOwnWords(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("user:s3cret"))
	for name, test := range map[string]struct {
		zone fakeZone
		lost bool
	}{
		"refused":    {zone: fakeZone{fail: &refusal{key}}},
		"unknown":    {zone: fakeZone{fail: errors.New("403 for " + key)}, lost: true},
		"no answer":  {zone: fakeZone{fail: fmt.Errorf("send: %w", &url.Error{Op: "Get", URL: "https://api.example.test/?key=" + key, Err: io.EOF})}, lost: true},
		"timeout":    {zone: fakeZone{fail: fmt.Errorf("%s: %w", key, context.DeadlineExceeded)}, lost: true},
		"unreadable": {zone: fakeZone{panics: true}, lost: true},
	} {
		_, err := account(t, &test.zone).List(t.Context(), "example.test", "example.test")
		var failure *Error
		if !errors.As(err, &failure) || failure.Lost != test.lost || !strings.HasPrefix(err.Error(), "Test could not read the records of example.test: ") {
			t.Errorf("%s: %v", name, err)
		}
		for ; err != nil; err = errors.Unwrap(err) {
			if strings.Contains(fmt.Sprintf("%v %+v", err, err), key) {
				t.Errorf("%s: the module's text got out: %v", name, err)
			}
		}
	}
}

func TestOpenNamesWhatIsMissing(t *testing.T) {
	names := map[string]bool{}
	for _, c := range companies.All() {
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
		linuxOnly := c.Name == "googleclouddns" && runtime.GOOS != "linux" // its key is a file: secretfile_other.go
		if _, err := Open(c.Name, settings, nil); err != nil && !linuxOnly {
			t.Errorf("%s: %v", c.Name, err)
		}
		if _, err := Open(c.Name, nil, nil); !errors.Is(err, companies.ErrSettings) {
			t.Errorf("%s without a key: %v", c.Name, err)
		}
	}
	if _, err := Open("cloudflare", map[string]string{"api_token": "1", "typo": "1"}, nil); !errors.Is(err, companies.ErrSettings) {
		t.Errorf("an unknown setting: %v", err)
	}
	if _, err := Open("nobody", nil, nil); !errors.Is(err, companies.ErrUnknownCompany) {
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
	zone, servers, err := Zone(t.Context(), lookup, "*.Link.boat.example.co.uk.")
	if company, ok := companies.Find(servers); err != nil || zone != "example.co.uk" || !ok || company.Name != "cloudflare" {
		t.Errorf("zone %q at %q, %v", zone, company.Name, err)
	}
	if _, _, err := Zone(t.Context(), lookup, "nobody.co.uk"); !errors.Is(err, ErrNoZone) {
		t.Errorf("err = %v, want ErrNoZone", err)
	}
	if _, _, err := Zone(t.Context(), lookup, "x.slow.test"); err == nil || errors.Is(err, ErrNoZone) {
		t.Errorf("a timeout counted as an answer: %v", err)
	}
	if company, _ := companies.Find([]string{"ns-12.awsdns-34.co.uk"}); company.Name != "route53" {
		t.Errorf("got %q", company.Name)
	}
	if company, ok := companies.Find([]string{"ns1.notcloudflare.com"}); ok {
		t.Errorf("got %q", company.Name)
	}
	if _, err := json.Marshal(companies.All()); err != nil {
		t.Error(err)
	}
}

func TestEveryCompanyHasAModule(t *testing.T) {
	for _, c := range companies.All() {
		if openers[c.Name] == nil {
			t.Errorf("%s is in the list and has no module", c.Name)
		}
	}
	if len(openers) != len(companies.All()) {
		t.Errorf("%d modules for %d companies", len(openers), len(companies.All()))
	}
}
