package tunnelcert

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
)

type fakeCloudflareRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

// fakeCloudflare is Cloudflare's API with the one zone example.test.
type fakeCloudflare struct {
	mu       sync.Mutex
	records  []fakeCloudflareRecord
	requests []string
	bodies   []string
	made     int
	// before answers a request instead of the zone when it returns an answer or an error.
	before func(*http.Request) (*http.Response, error)
}

func newFakeCloudflare() *fakeCloudflare { return &fakeCloudflare{} }

func fakeAnswer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func (f *fakeCloudflare) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	before := f.before
	f.mu.Unlock()
	if before != nil {
		if answer, err := before(r); answer != nil || err != nil {
			return answer, err
		}
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		return fakeAnswer(http.StatusForbidden, `{"success":false,"errors":[{"code":9109,"message":"Invalid access token"}]}`), nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/client/v4/zones")
	var result any
	switch {
	case path == "":
		result = []map[string]string{{"id": "zone1", "name": "example.test"}}
	case r.Method == http.MethodGet:
		query, found := r.URL.Query(), []fakeCloudflareRecord{}
		for _, record := range f.records {
			if name := query.Get("name"); name != "" && name != record.Name || query.Has("type") && query.Get("type") != record.Type ||
				query.Has("content.exact") && query.Get("content.exact") != record.Content || !strings.Contains(record.Content, query.Get("content.contains")) {
				continue
			}
			found = append(found, record)
		}
		result = found
	case r.Method == http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(body))
		var record fakeCloudflareRecord
		if err := json.Unmarshal(body, &record); err != nil {
			return nil, err
		}
		if !strings.HasSuffix(record.Name, "example.test") {
			record.Name += ".example.test"
		}
		if slices.ContainsFunc(f.records, func(o fakeCloudflareRecord) bool {
			return o.Name == record.Name && o.Type == record.Type && o.Content == record.Content
		}) {
			return fakeAnswer(http.StatusBadRequest, `{"success":false,"errors":[{"code":81058,"message":"An identical record already exists."}]}`), nil
		}
		f.made++
		record.ID = fmt.Sprintf("cf%d", f.made)
		f.records = append(f.records, record)
		result = record
	case r.Method == http.MethodDelete:
		id := path[strings.LastIndex(path, "/")+1:]
		i := slices.IndexFunc(f.records, func(o fakeCloudflareRecord) bool { return o.ID == id })
		if i < 0 {
			return fakeAnswer(http.StatusNotFound, `{"success":false,"errors":[{"code":81044,"message":"Record does not exist."}]}`), nil
		}
		result = f.records[i]
		f.records = slices.Delete(f.records, i, i+1)
	}
	data, err := json.Marshal(map[string]any{"success": true, "result": result, "result_info": map[string]int{"page": 1, "per_page": 100, "total_count": 1}})
	return fakeAnswer(http.StatusOK, string(data)), err
}

// sent counts the requests of a method; "" counts all.
func (f *fakeCloudflare) sent(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, method) {
			count++
		}
	}
	return count
}

func (f *fakeCloudflare) forgetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

func (f *fakeCloudflare) put(kind, name, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made++
	f.records = append(f.records, fakeCloudflareRecord{ID: fmt.Sprintf("cf%d", f.made), Type: kind, Name: name, Content: content, TTL: 60})
}

func (f *fakeCloudflare) values(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	values := []string{}
	for _, r := range f.records {
		if r.Name == name {
			values = append(values, r.Type+" "+strings.Trim(r.Content, `"`))
		}
	}
	return values
}

func recordsDatabase(t *testing.T) *db.DB {
	_, database := distributionBudgetTestDatabase(t)
	return database
}

func newTestDNSRecords(t *testing.T, database *db.DB, company http.RoundTripper, change ...func(*DNSRecordsConfig)) *DNSRecords {
	t.Helper()
	cfg := DNSRecordsConfig{Company: "cloudflare", Settings: map[string]string{"api_token": "test-token"}, Database: database, Bases: []string{"example.test"},
		Resolver: &testTXTResolver{}, HTTPClient: &http.Client{Transport: company},
		NameServers: func(_ context.Context, name string) ([]*net.NS, error) {
			if name == "example.test." {
				return []*net.NS{{Host: "ada.ns.cloudflare.com."}}, nil
			}
			return nil, &net.DNSError{IsNotFound: true}
		}}
	for _, c := range change {
		c(&cfg)
	}
	p, err := NewDNSRecords(cfg)
	if err != nil {
		t.Fatal(err)
	}
	admission := newAddressAdmission()
	p.admission = func(string) (AddressAdmission, error) { return admission, nil }
	return p
}

func testHost(t *testing.T, database *db.DB) string {
	t.Helper()
	host := fmt.Sprintf("n%d.example.test", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = database.Pool().Exec(context.Background(), `DELETE FROM paperboat.dns_records WHERE name=$1 OR right(name,length($1)+1)='.'||$1`, host)
	})
	return host
}

func TestAddressRecordsAreOursOnlyWhenNotedOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	p := newTestDNSRecords(t, database, company)
	host, ctx := testHost(t, database), t.Context()
	made, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 7}, false)
	if err != nil {
		t.Fatal(err)
	}
	if company.sent("POST") != 1 || strings.Contains(company.bodies[0], `"proxied":true`) || !strings.Contains(company.bodies[0], `"ttl":60`) {
		t.Fatalf("sent %v", company.bodies)
	}
	if got, err := p.ListAddressRecords(ctx, host, "route_1"); err != nil || len(got) != 1 || got[0] != made {
		t.Fatalf("own records %+v, %v", got, err)
	}
	if _, err := p.ListAddressRecords(ctx, host, "route_2"); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("another owner's list: %v", err)
	}
	if _, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_2", Generation: 1}, false); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("another owner took the record: %v", err)
	}
	stranger := made
	stranger.Owner = "route_2"
	if err := p.DeleteAddressRecord(ctx, stranger); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("another owner's deletion: %v", err)
	}
	// A record somebody made by hand on the same name is never ours, and survives.
	company.put("A", host, "9.9.9.9")
	if _, err := p.ListAddressRecords(ctx, host, "route_1"); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("a record made by hand: %v", err)
	}
	if err := p.DeleteAddressRecord(ctx, made); err != nil {
		t.Fatal(err)
	}
	if got := company.values(host); !slices.Equal(got, []string{"A 9.9.9.9"}) {
		t.Fatalf("left at the company: %v", got)
	}
	before := company.sent("")
	if err := p.DeleteAddressRecord(ctx, made); err != nil || company.sent("") != before {
		t.Fatalf("a repeated deletion: %v, %d requests", err, company.sent("")-before)
	}

	named := "c." + host
	company.put("CNAME", named, "elsewhere.example.test")
	if _, err := p.ListAddressRecords(ctx, named, "route_1"); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("a name with a CNAME: %v", err)
	}
}

func TestARecordDeletedByHandIsNotOursLaterOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	p := newTestDNSRecords(t, database, company)
	host, ctx := testHost(t, database), t.Context()
	if _, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false); err != nil {
		t.Fatal(err)
	}
	company.mu.Lock()
	company.records = nil
	company.mu.Unlock()
	// Just confirmed: the company may list it late, so it is neither forgotten nor made twice.
	if got, err := p.ListAddressRecords(ctx, host, "route_1"); err != nil || len(got) != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false); !isAddressErrorKind(err, AddressPublicationPending) || company.sent("POST") != 1 {
		t.Fatalf("made again at once: %v", err)
	}
	if _, err := database.Pool().Exec(ctx, `UPDATE paperboat.dns_records SET created_at=now()-interval '2 hours',added_at=now()-interval '2 hours' WHERE name=$1`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListAddressRecords(ctx, host, "route_1"); err != nil {
		t.Fatal(err)
	}
	company.put("A", host, "8.8.8.8")
	if _, err := p.ListAddressRecords(ctx, host, "route_1"); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("somebody else's later record counted as ours: %v", err)
	}
}

func TestAnUncertainAddressWriteIsSentOnceOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	lost := errors.New("private transport diagnostic")
	p := newTestDNSRecords(t, database, company)
	host, ctx := testHost(t, database), t.Context()
	company.before = func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost {
			return nil, nil
		}
		company.put("A", host, "8.8.8.8") // it arrived, only the answer was lost
		return nil, lost
	}
	_, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 7}, false)
	if !isAddressErrorKind(err, AddressPublicationPending) || !errors.Is(err, lost) || company.sent("POST") != 1 {
		t.Fatalf("%d writes, %v", company.sent("POST"), err)
	}
	if got, err := p.ListAddressRecords(ctx, host, "route_1"); err != nil || len(got) != 1 || got[0].Generation != 7 {
		t.Fatalf("the record was not found again: %+v, %v", got, err)
	}
}

func TestAddressFailuresKeepTheirCauseAndNeverTheKeyOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	read, closed := errors.New("body read diagnostic"), errors.New("body close diagnostic")
	for name, test := range map[string]struct {
		answer *http.Response
		cause  error
		status int
	}{
		"read":    {answer: &http.Response{StatusCode: 200, Header: http.Header{}, Body: &providerTestBody{reader: failingReader{read}}}, cause: read},
		"close":   {answer: &http.Response{StatusCode: 200, Header: http.Header{}, Body: &providerTestBody{reader: strings.NewReader("{}"), closeErr: closed}}, cause: closed},
		"no JSON": {answer: fakeAnswer(200, "test-token")},
		"too big": {answer: fakeAnswer(200, strings.Repeat(" ", maxDNSResponse+1)), cause: errDNSResponse},
		"refused": {answer: fakeAnswer(403, `{"success":false,"errors":[{"code":1,"message":"the key test-token is wrong"}]}`), status: 403},
		"redirect": {answer: &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://elsewhere.example.test/"}},
			Body: io.NopCloser(strings.NewReader(""))}},
	} {
		t.Run(name, func(t *testing.T) {
			company := newFakeCloudflare()
			company.before = func(*http.Request) (*http.Response, error) { return test.answer, nil }
			p := newTestDNSRecords(t, database, company)
			_, err := p.CreateAddressRecord(t.Context(), AddressRecord{Hostname: testHost(t, database), Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false)
			var status interface{ DiagnosticStatus() int }
			if !isAddressErrorKind(err, AddressPublicationPending) || test.cause != nil && !errors.Is(err, test.cause) || !errors.As(err, &status) ||
				test.status != 0 && status.DiagnosticStatus() != test.status {
				t.Fatalf("error %v", err)
			}
			if company.sent("") != 1 || strings.Contains(err.Error(), "test-token") {
				t.Fatalf("%d requests, %v", company.sent(""), err)
			}
		})
	}
}

type failingBlockAdmission struct {
	AddressAdmission
	cause      error
	retryAfter string
}

func (a *failingBlockAdmission) Block(_ context.Context, retryAfter string) error {
	a.retryAfter = retryAfter
	return a.cause
}

func TestA429BlocksTheZoneOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	company.before = func(*http.Request) (*http.Response, error) {
		answer := fakeAnswer(http.StatusTooManyRequests, `{"success":false}`)
		answer.Header.Set("Retry-After", "7")
		return answer, nil
	}
	p := newTestDNSRecords(t, database, company)
	host := testHost(t, database)
	if _, err := p.ListAddressRecords(t.Context(), host, "route_1"); !isAddressErrorKind(err, AddressPublicationPending) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.ListAddressRecords(ctx, host, "route_1"); !isAddressErrorKind(err, AddressPublicationPending) || company.sent("") != 1 {
		t.Fatalf("%d requests, %v", company.sent(""), err)
	}

	failing := &failingBlockAdmission{AddressAdmission: newAddressAdmission(), cause: errors.New("private budget diagnostic")}
	p = newTestDNSRecords(t, database, company)
	p.admission = func(string) (AddressAdmission, error) { return failing, nil }
	_, err := p.ListAddressRecords(t.Context(), host, "route_1")
	var status interface{ DiagnosticStatus() int }
	if !errors.Is(err, failing.cause) || failing.retryAfter != "7" || !errors.As(err, &status) || status.DiagnosticStatus() != http.StatusTooManyRequests || strings.Contains(err.Error(), "private") {
		t.Fatalf("a back-off that could not be stored: %v", err)
	}
}

func TestAReservedStepPaysForAListAndADeletionOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	host := testHost(t, database)
	if _, err := newTestDNSRecords(t, database, company).CreateAddressRecord(t.Context(), AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false); err != nil {
		t.Fatal(err)
	}
	company.forgetRequests()
	p := newTestDNSRecords(t, database, company) // a new server asks for the zone's id too
	admission := newAddressAdmission()
	p.admission = func(string) (AddressAdmission, error) { return admission, nil }
	credit := func(tokens float64) {
		admission.mu.Lock()
		admission.tokens, admission.updated = tokens, time.Now()
		admission.mu.Unlock()
	}
	credit(addressStepCalls - 1)
	if _, _, err := p.ReserveAddressStep(t.Context(), host); !isAddressErrorKind(err, AddressPublicationPending) || company.sent("") != 0 {
		t.Fatalf("a partial budget admitted a step: %v", err)
	}
	credit(addressStepCalls)
	reserved, release, err := p.ReserveAddressStep(t.Context(), host)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	records, err := p.ListAddressRecords(reserved, host, "route_1")
	if err != nil || len(records) != 1 {
		t.Fatalf("%+v, %v", records, err)
	}
	if err := p.DeleteAddressRecord(reserved, records[0]); err != nil || company.sent("") != addressStepCalls || company.sent("DELETE") != 1 {
		t.Fatalf("%v: %v", err, company.requests)
	}
}

func TestPrivateAddressesOnlyWhereAllowedOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	p := newTestDNSRecords(t, database, company)
	host := testHost(t, database)
	for _, test := range []struct {
		address string
		private bool
		ok      bool
	}{
		{"10.1.2.3", false, false}, {"127.0.0.1", true, false}, {"169.254.169.254", true, false}, {"0.0.0.0", true, false}, {"fe80::1", true, false},
		{"10.1.2.3", true, true}, {"100.64.0.9", true, true}, {"fd12::3", true, true},
	} {
		_, err := p.CreateAddressRecord(t.Context(), AddressRecord{Hostname: host, Address: test.address, Owner: "machine_1", Generation: 1, Private: test.private}, true)
		if (err == nil) != test.ok {
			t.Errorf("%+v: %v", test, err)
		}
	}
	if got := company.values(host); len(got) != 3 {
		t.Errorf("made %v", got)
	}
	if _, err := p.CreateAddressRecord(t.Context(), AddressRecord{Hostname: host, Address: "2606:4700:4700::1111", Owner: "machine_1", Generation: 1}, false); !isAddressErrorKind(err, AddressPublicationUnsupported) {
		t.Errorf("an unverified IPv6 address: %v", err)
	}
}

func challenge(host, value string) DNS01Record {
	return DNS01Record{Domain: host, Name: "_acme-challenge." + host, Value: value, TTL: time.Minute}
}

func TestCertificateRecordsAreMadeRetriedAndRemovedOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	p := newTestDNSRecords(t, database, company)
	host, ctx := testHost(t, database), t.Context()
	company.put("TXT", "_acme-challenge."+host, `"somebody-elses"`)
	failures := 2
	company.before = func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && failures > 0 {
			failures--
			return fakeAnswer(http.StatusBadGateway, `{}`), nil
		}
		return nil, nil
	}
	first, err := p.Present(ctx, challenge(host, "one"))
	if err != nil || company.sent("POST") != 3 {
		t.Fatalf("%d writes, %v", company.sent("POST"), err)
	}
	second, err := p.Present(ctx, challenge(host, "two"))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := p.Present(ctx, challenge(host, "two")); err != nil || again.ProviderID != second.ProviderID || company.sent("POST") != 4 {
		t.Fatalf("the same record again: %+v, %v, %d writes", again, err, company.sent("POST"))
	}
	if err := p.Cleanup(ctx, first); err != nil {
		t.Fatal(err)
	}
	if got := company.values("_acme-challenge." + host); !slices.Equal(got, []string{"TXT somebody-elses", "TXT two"}) {
		t.Fatalf("left %v", got)
	}
	// A record of another owner is not reachable through the certificate path.
	id, err := p.Create(ctx, "test_fixture", dnsrecords.Record{Name: "f." + host, Type: "TXT", Value: "v"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := challenge(host, "v")
	fixture.ProviderID = id
	if err := p.Cleanup(ctx, fixture); err != nil || len(company.values("f."+host)) != 1 {
		t.Fatalf("a foreign record was removed: %v", err)
	}
}

func TestSweepRemovesOnlyOldCertificateRecordsOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	host, ctx := testHost(t, database), t.Context()
	p := newTestDNSRecords(t, database, company, func(c *DNSRecordsConfig) { c.WriteBase = host })
	name := "_acme-challenge." + host
	company.put("TXT", name, `"by-hand"`)
	for _, value := range []string{"old", "new"} {
		if _, err := p.Present(ctx, challenge(host, value)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool().Exec(ctx, `UPDATE paperboat.dns_records SET created_at=now()-interval '2 hours' WHERE name=$1 AND value='old'`, name); err != nil {
		t.Fatal(err)
	}
	company.before = func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			return fakeAnswer(http.StatusForbidden, `{"success":false}`), nil
		}
		return nil, nil
	}
	if err := p.SweepStale(ctx, time.Hour); err == nil {
		t.Fatal("a failed deletion was not reported")
	}
	company.before = nil
	if err := p.SweepStale(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := company.values(name); !slices.Equal(got, []string{"TXT by-hand", "TXT new"}) {
		t.Fatalf("left %v", got)
	}
}

func TestNamesOutsideTheServersDomainsSendNothingOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	ctx := t.Context()
	p := newTestDNSRecords(t, database, company)
	for _, name := range []string{"other.test", "notexample.test", "example.test.evil.test"} {
		if _, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: name, Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false); err == nil {
			t.Errorf("%s was accepted", name)
		}
		if _, err := p.Present(ctx, challenge(name, "v")); err == nil {
			t.Errorf("a certificate record for %s was accepted", name)
		}
	}
	// A staging server that shares its key with production writes TXT records under its own name only.
	staging := newTestDNSRecords(t, database, company, func(c *DNSRecordsConfig) { c.WriteBase = "stg.example.test." })
	for _, name := range []string{"example.test", "prod.example.test", "xstg.example.test"} {
		if _, err := staging.Present(ctx, challenge(name, "v")); !errors.Is(err, ErrDNSWriteOutsideBase) {
			t.Errorf("write to %s: %v", name, err)
		}
		if err := staging.Cleanup(ctx, DNS01Record{Name: "_acme-challenge." + name, ProviderID: "record_123"}); !errors.Is(err, ErrDNSWriteOutsideBase) {
			t.Errorf("delete of %s: %v", name, err)
		}
	}
	record := AddressRecord{Hostname: "edge.stg.example.test", Address: "8.8.8.8", Owner: "route_1", Generation: 1}
	if _, err := staging.CreateAddressRecord(ctx, record, false); !errors.Is(err, ErrDNSWriteOutsideBase) {
		t.Errorf("an address record under a write base: %v", err)
	}
	record.ProviderID = "record_123"
	if err := staging.DeleteAddressRecord(ctx, record); !errors.Is(err, ErrDNSWriteOutsideBase) {
		t.Errorf("an address deletion under a write base: %v", err)
	}
	if company.sent("") != 0 {
		t.Errorf("sent %v", company.requests)
	}
}

// fakePorkbun is a company whose module, like many, deletes every record of a name and type. The module uses the default transport.
type fakePorkbun struct {
	mu        sync.Mutex
	records   []dnsrecords.Record
	afterwork func(path string) *http.Response // answers after the work is done, instead of the usual answer
}

func (f *fakePorkbun) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	time.Sleep(time.Millisecond) // lets two servers overlap
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/json/v3/dns/"), "/")
	answer := map[string]any{"status": "SUCCESS"}
	switch path[0] {
	case "retrieve":
		listed := []map[string]string{}
		for _, record := range f.records {
			listed = append(listed, map[string]string{"name": record.Name, "type": record.Type, "content": record.Value, "ttl": "600"})
		}
		answer["records"] = listed
	case "create":
		var record struct{ Name, Type, Content string }
		if err := json.Unmarshal(body, &record); err != nil {
			return nil, err
		}
		f.records = append(f.records, dnsrecords.Record{Name: record.Name + ".example.test", Type: record.Type, Value: record.Content})
	case "deleteByNameType":
		f.records = slices.DeleteFunc(f.records, func(o dnsrecords.Record) bool { return o.Type == path[2] && o.Name == path[3]+".example.test" })
	}
	if f.afterwork != nil {
		if other := f.afterwork(path[0]); other != nil {
			return other, nil
		}
	}
	data, err := json.Marshal(answer)
	return fakeAnswer(http.StatusOK, string(data)), err
}

func (f *fakePorkbun) values() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	values := []string{}
	for _, r := range f.records {
		values = append(values, r.Value)
	}
	slices.Sort(values)
	return values
}

func atPorkbun(t *testing.T, company *fakePorkbun) func(*DNSRecordsConfig) {
	usual := http.DefaultTransport
	http.DefaultTransport = company
	t.Cleanup(func() { http.DefaultTransport = usual })
	return func(c *DNSRecordsConfig) {
		c.Company, c.Settings = "porkbun", map[string]string{"api_key": "test-key", "api_secret_key": "test-secret"}
	}
}

func TestSomebodyElsesRecordStaysOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	host, ctx := testHost(t, database), t.Context()
	theirs := dnsrecords.Record{Name: "_acme-challenge." + host, Type: "TXT", Value: "theirs"}
	company := &fakePorkbun{records: []dnsrecords.Record{theirs}}
	p := newTestDNSRecords(t, database, nil, atPorkbun(t, company))
	made, err := p.Present(ctx, challenge(host, "ours"))
	if err != nil {
		t.Fatal(err)
	}
	kept := func() (n int) {
		if err := database.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.dns_records WHERE id=$1 AND kept_at IS NOT NULL`, made.ProviderID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := p.Cleanup(ctx, made); err != nil || !slices.Equal(company.values(), []string{"ours", "theirs"}) || kept() != 1 {
		t.Fatalf("%v, left %v, noted %d", err, company.values(), kept())
	}
	if err := p.Delete(ctx, challengeOwner, made.ProviderID); !errors.Is(err, dnsrecords.ErrOthersRecords) {
		t.Fatalf("a deletion that did not happen: %v", err)
	}
	// Once theirs is gone, the sweep removes ours.
	company.mu.Lock()
	company.records = slices.DeleteFunc(company.records, func(r dnsrecords.Record) bool { return r == theirs })
	company.mu.Unlock()
	if _, err := database.Pool().Exec(ctx, `UPDATE paperboat.dns_records SET created_at=now()-interval '2 hours' WHERE id=$1`, made.ProviderID); err != nil {
		t.Fatal(err)
	}
	if err := p.SweepStale(ctx, time.Hour); err != nil || len(company.values()) != 0 || kept() != 0 {
		t.Fatalf("%v, left %v", err, company.values())
	}
}

func TestARecordFromBeforeIsNotTakenOverOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	p := newTestDNSRecords(t, database, company)
	host, ctx := testHost(t, database), t.Context()
	noted := func() (n int) {
		if err := database.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.dns_records WHERE right(name,length($1))=$1`, host).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	name := "_acme-challenge." + host
	company.put("TXT", name, `"same"`)
	if _, err := p.Present(ctx, challenge(host, "same")); !errors.Is(err, dnsrecords.ErrOthersRecords) || company.sent("POST") != 0 || noted() != 0 {
		t.Fatalf("%v, %d writes, %d noted", err, company.sent("POST"), noted())
	}
	// Made by hand between the look and the write: the company refuses ours.
	company.put("A", host, "8.8.8.8")
	if _, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false); err == nil || noted() != 0 {
		t.Fatalf("%v, %d noted", err, noted())
	}
	if _, err := p.ListAddressRecords(ctx, host, "route_1"); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("somebody else's record: %v", err)
	}
	// A row the company never confirmed deletes nothing.
	if _, err := database.Pool().Exec(ctx, `INSERT INTO paperboat.dns_records(id,zone,name,type,value,owner_id,generation,created_at)
 VALUES('never_'||md5($1),'example.test','_acme-challenge.'||$1,'TXT','same',$2,1,now()-interval '2 hours'),('nevera_'||md5($1),'example.test',$1,'A','8.8.8.8','route_1',1,now()-interval '2 hours')`, host, challengeOwner); err != nil {
		t.Fatal(err)
	}
	if err := p.SweepStale(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteAddressRecord(ctx, AddressRecord{ProviderID: fmt.Sprintf("nevera_%x", md5.Sum([]byte(host))), Hostname: host, Address: "8.8.8.8", Owner: "route_1", Generation: 1}); !isAddressErrorKind(err, AddressPublicationConflict) {
		t.Fatalf("a record nobody confirmed: %v", err)
	}
	if company.sent("DELETE") != 0 || !slices.Equal(company.values(name), []string{"TXT same"}) || !slices.Equal(company.values(host), []string{"A 8.8.8.8"}) {
		t.Fatalf("%d deletions, left %v %v", company.sent("DELETE"), company.values(name), company.values(host))
	}
}

func TestALostAnswerIsFoundAgainOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	company := newFakeCloudflare()
	p := newTestDNSRecords(t, database, company)
	host, ctx := testHost(t, database), t.Context()
	name, first := "_acme-challenge."+host, true
	company.before = func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || !first {
			return nil, nil
		}
		first = false
		company.put("TXT", name, `"v"`) // it arrived; the second try is refused as a copy
		return nil, errors.New("connection reset")
	}
	made, err := p.Present(ctx, challenge(host, "v"))
	if err != nil || company.sent("POST") != 2 {
		t.Fatalf("%v, %d writes", err, company.sent("POST"))
	}
	if err := p.Cleanup(ctx, made); err != nil || len(company.values(name)) != 0 {
		t.Fatalf("%v, left %v", err, company.values(name))
	}
}

func TestTwoServersShareANameOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	host, ctx := testHost(t, database), t.Context()
	company := &fakePorkbun{}
	at := atPorkbun(t, company)
	var servers sync.WaitGroup
	for server := range 2 {
		p := newTestDNSRecords(t, database, nil, at)
		servers.Go(func() {
			for round := range 8 {
				value := fmt.Sprintf("s%d-r%d", server, round)
				made, err := p.Present(ctx, challenge(host, value))
				if err != nil {
					t.Errorf("%s: %v", value, err)
					return
				}
				if !slices.Contains(company.values(), value) {
					t.Errorf("%s is gone while its certificate is ordered", value)
				}
				if err := p.Cleanup(ctx, made); err != nil {
					t.Errorf("%s: %v", value, err)
				}
			}
		})
	}
	servers.Wait()
	if left := company.values(); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestADeletionThatStopsHalfwayIsFinishedLaterOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	host, ctx := testHost(t, database), t.Context()
	company := &fakePorkbun{}
	p := newTestDNSRecords(t, database, nil, atPorkbun(t, company))
	old, err := p.Present(ctx, challenge(host, "old"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Present(ctx, challenge(host, "needed")); err != nil {
		t.Fatal(err)
	}
	deleted := false
	company.afterwork = func(path string) *http.Response { // both are gone, then nothing answers
		if deleted = deleted || path == "deleteByNameType"; deleted {
			return fakeAnswer(http.StatusBadGateway, "the key test-secret")
		}
		return nil
	}
	if err := p.Cleanup(ctx, old); err == nil || strings.Contains(err.Error(), "test-secret") {
		t.Fatalf("half a deletion: %v", err)
	}
	company.afterwork = nil
	if err := p.Cleanup(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, found, err := p.Made(ctx, challengeOwner, old.ProviderID); err != nil || found {
		t.Fatalf("still noted: %v, %v", found, err)
	}
	// The one that is still needed is made again when its order is tried again.
	if _, err := database.Pool().Exec(ctx, `UPDATE paperboat.dns_records SET added_at=now()-interval '3 minutes' WHERE name=$1`, "_acme-challenge."+host); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Present(ctx, challenge(host, "needed")); err != nil || !slices.Equal(company.values(), []string{"needed"}) {
		t.Fatalf("%v, left %v", err, company.values())
	}
}

// fakeNamecheap is a company that knows only the whole zone.
type fakeNamecheap struct {
	mu    sync.Mutex
	hosts [][3]string // name, type, address
}

func (f *fakeNamecheap) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	time.Sleep(5 * time.Millisecond) // lets two servers overlap
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := ""
	switch r.PostForm.Get("Command") {
	case "namecheap.domains.getTldList":
		answer = `<Tlds><Tld Name="test"/></Tlds>`
	case "namecheap.domains.dns.getHosts":
		for _, h := range f.hosts {
			answer += fmt.Sprintf(`<host Name="%s" Type="%s" Address="%s" TTL="60"/>`, h[0], h[1], h[2])
		}
		answer = `<DomainDNSGetHostsResult Domain="example.test" IsUsingOurDNS="true">` + answer + `</DomainDNSGetHostsResult>`
	case "namecheap.domains.dns.setHosts":
		f.hosts = nil
		for i := 1; r.PostForm.Has(fmt.Sprintf("HostName%d", i)); i++ {
			f.hosts = append(f.hosts, [3]string{r.PostForm.Get(fmt.Sprintf("HostName%d", i)), r.PostForm.Get(fmt.Sprintf("RecordType%d", i)), r.PostForm.Get(fmt.Sprintf("Address%d", i))})
		}
		answer = `<DomainDNSSetHostsResult Domain="example.test" IsSuccess="true"/>`
	}
	return fakeAnswer(http.StatusOK, `<ApiResponse Status="OK"><Errors/><CommandResponse>`+answer+`</CommandResponse></ApiResponse>`), nil
}

func TestWholeZoneCompaniesLoseNoChangeOnPostgres(t *testing.T) {
	database := recordsDatabase(t)
	host, ctx := testHost(t, database), t.Context()
	company := &fakeNamecheap{hosts: [][3]string{{"www", "A", "198.51.100.7"}}}
	usual := http.DefaultTransport
	http.DefaultTransport = company
	t.Cleanup(func() { http.DefaultTransport = usual })
	var servers sync.WaitGroup
	for server := range 3 {
		p := newTestDNSRecords(t, database, nil, func(c *DNSRecordsConfig) {
			c.Company, c.Settings = "namecheap", map[string]string{"api_key": "test-key", "user": "test", "client_ip": "198.51.100.1"}
		})
		servers.Go(func() {
			name := fmt.Sprintf("s%d.%s", server, host)
			if server == 0 {
				if _, err := p.CreateAddressRecord(ctx, AddressRecord{Hostname: name, Address: "8.8.8.8", Owner: "route_1", Generation: 1}, false); err != nil {
					t.Error(err)
				}
				return
			}
			gone, err := p.Present(ctx, challenge(name, "gone"))
			if err == nil {
				_, err = p.Present(ctx, challenge(name, "stays"))
			}
			if err == nil {
				err = p.Cleanup(ctx, gone)
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	servers.Wait()
	if len(company.hosts) != 4 || company.hosts[0] != [3]string{"www", "A", "198.51.100.7"} {
		t.Fatalf("left %v", company.hosts)
	}
}

func TestOnlyPublicAddressesArePublished(t *testing.T) {
	for address, public := range map[string]bool{"8.8.8.8": true, "2606:4700:4700::1111": true, "10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::1": false, "fec0::1": false, "2001:db8::1": false} {
		if publicAddress(netip.MustParseAddr(address)) != public {
			t.Errorf("%s: public is not %v", address, public)
		}
	}
}
