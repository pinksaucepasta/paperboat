package tunnelcert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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
