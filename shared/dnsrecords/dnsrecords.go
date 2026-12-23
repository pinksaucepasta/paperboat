// Package dnsrecords adds, reads and deletes DNS records at the company that holds a domain, through the libdns modules
// (companies.go). It never replaces records: some modules lose others then (headscale does the same, hscontrol/dns/provider.go).
// Who made a record is the caller's to know; the server keeps its own list.
package dnsrecords

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/libdns/cloudflare"
	"github.com/libdns/libdns"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Field is one setting of a company's key.
type Field struct {
	Name, Label      string
	Secret, Required bool
}

// Company is a DNS company, or a kind of name server, that Paperboat can use.
type Company struct {
	Name, Label string
	Fields      []Field

	nameServers []string // the domains of its name servers; one with a leading dot is any part of the name
	minTTL      int      // seconds
	exactDelete bool     // its module deletes only the record it is given, read in its code
	open        func(map[string]string) provider
}

type provider interface {
	libdns.RecordGetter
	libdns.RecordAppender
	libdns.RecordDeleter
}

// Companies are all companies, by name.
func Companies() []Company { return slices.Clone(companies) }

// Lookup finds a company by its name.
func Lookup(name string) (Company, bool) {
	i := slices.IndexFunc(companies, func(c Company) bool { return c.Name == name })
	if i < 0 {
		return Company{}, false
	}
	return companies[i], true
}

// Record is an A, AAAA, CNAME or TXT record. Name is the whole name without the last dot.
type Record struct {
	Name, Type, Value string
}

const (
	callTimeout  = 60 * time.Second // some companies need several requests for one record
	maxFieldSize = 16 << 10         // a service account's JSON key
	ttlSeconds   = 60
)

var (
	ErrUnknownCompany = errors.New("Paperboat cannot use this DNS company")
	ErrSettings       = errors.New("the DNS company's settings are not complete")
)

// Account is one key at one company.
type Account struct {
	company  Company
	provider provider
	secrets  []string
}

// Open checks the settings and prepares the account; it sends nothing. client carries the requests of Cloudflare, the only
// module that takes one; nil is the default client.
func Open(company string, settings map[string]string, client *http.Client) (*Account, error) {
	c, ok := Lookup(company)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownCompany, company)
	}
	values := map[string]string{}
	a := &Account{company: c}
	for _, f := range c.Fields {
		value := strings.TrimSpace(settings[f.Name])
		if value == "" {
			if f.Required {
				return nil, fmt.Errorf("%w: %s needs %s (%s)", ErrSettings, c.Label, f.Name, f.Label)
			}
			continue
		}
		if len(value) > maxFieldSize || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("%w: %s of %s is not valid", ErrSettings, f.Name, c.Label)
		}
		values[f.Name] = value
		if f.Secret {
			a.secrets = append(a.secrets, value, url.QueryEscape(value), url.PathEscape(value))
		}
	}
	for name := range settings {
		if !slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Name == name }) {
			return nil, fmt.Errorf("%w: %s has no setting %s", ErrSettings, c.Label, name)
		}
	}
	a.provider = c.open(values)
	if p, ok := a.provider.(*cloudflare.Provider); ok {
		if client == nil {
			client = &http.Client{Timeout: callTimeout}
		}
		p.HTTPClient = oneName{client}
	}
	return a, nil
}

// Company is the company of this account.
func (a *Account) Company() Company { return a.company }

// LimitsRequests reports whether the company's requests go through the client given to Open.
func (a *Account) LimitsRequests() bool {
	_, ok := a.provider.(*cloudflare.Provider)
	return ok
}

type listedName struct{}

// oneName makes Cloudflare list one name instead of the whole zone.
type oneName struct{ client *http.Client }

func (o oneName) Do(request *http.Request) (*http.Response, error) {
	name, _ := request.Context().Value(listedName{}).(string)
	if query := request.URL.Query(); name != "" && request.Method == http.MethodGet && query.Has("page") {
		query.Set("name", name)
		request.URL.RawQuery = query.Encode()
	}
	return o.client.Do(request)
}

// List reads the records of one name.
func (a *Account) List(ctx context.Context, zone, name string) ([]Record, error) {
	all, err := a.list(context.WithValue(ctx, listedName{}, clean(name)), zone)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r Record) bool { return r.Name != clean(name) }), nil
}

func (a *Account) list(ctx context.Context, zone string) ([]Record, error) {
	found, err := a.call(ctx, "read the records of "+zone, func(ctx context.Context) ([]libdns.Record, error) {
		return a.provider.GetRecords(ctx, clean(zone)+".")
	})
	if err != nil {
		return nil, err
	}
	records := make([]Record, 0, len(found))
	for _, r := range found {
		if r != nil {
			records = append(records, fromLibdns(r.RR(), zone))
		}
	}
	return records, nil
}

// Add adds one record beside those the name already has.
func (a *Account) Add(ctx context.Context, zone string, record Record) error {
	rr, err := a.toLibdns(record, zone)
	if err != nil {
		return err
	}
	_, err = a.call(ctx, "add the "+record.Type+" record "+record.Name, func(ctx context.Context) ([]libdns.Record, error) {
		return a.provider.AppendRecords(ctx, clean(zone)+".", []libdns.Record{rr})
	})
	return err
}

// Delete deletes exactly this record. Some modules delete every record of the name and type (Porkbun, GoDaddy): what they took
// too is added again.
func (a *Account) Delete(ctx context.Context, zone string, record Record) error {
	rr, err := a.toLibdns(record, zone)
	if err != nil {
		return err
	}
	remove := func() error {
		_, err := a.call(ctx, "delete the "+record.Type+" record "+record.Name, func(ctx context.Context) ([]libdns.Record, error) {
			return a.provider.DeleteRecords(ctx, clean(zone)+".", []libdns.Record{rr})
		})
		return err
	}
	if a.company.exactDelete {
		return remove()
	}
	before, err := a.List(ctx, zone, record.Name)
	if err != nil {
		return err
	}
	record = normal(record)
	err = remove() // also when it is not listed: some companies list a new record late
	// Also after a failure, and when the caller gave up: the others may be gone by now.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*callTimeout)
	defer cancel()
	if err != nil {
		if now, listErr := a.List(ctx, zone, record.Name); listErr == nil && !slices.Contains(now, record) {
			err = nil
		}
	}
	others := slices.DeleteFunc(before, func(r Record) bool { return r == record || r.Type != record.Type })
	if len(others) == 0 {
		return err
	}
	return errors.Join(err, a.restore(ctx, zone, record.Name, others))
}

// restore adds the records of name that are missing now.
func (a *Account) restore(ctx context.Context, zone, name string, want []Record) error {
	now, err := a.List(ctx, zone, name)
	if err != nil {
		return err
	}
	var failed []error
	for _, r := range want {
		if !slices.Contains(now, r) {
			failed = append(failed, a.Add(ctx, zone, r))
		}
	}
	return errors.Join(failed...)
}

func (a *Account) toLibdns(record Record, zone string) (libdns.Record, error) {
	record = normal(record)
	zone = clean(zone)
	if record.Name != zone && !strings.HasSuffix(record.Name, "."+zone) || len(record.Name) > 253 || zone == "" {
		return nil, fmt.Errorf("the name %s is not in the zone %s", record.Name, zone)
	}
	name := libdns.RelativeName(record.Name, zone)
	ttl := time.Duration(max(ttlSeconds, a.company.minTTL)) * time.Second
	switch record.Type {
	case "A", "AAAA":
		ip, err := netip.ParseAddr(record.Value)
		if err != nil || ip.Is4() != (record.Type == "A") {
			return nil, fmt.Errorf("the %s record %s has no such address", record.Type, record.Name)
		}
		return libdns.Address{Name: name, TTL: ttl, IP: ip}, nil
	case "TXT":
		if record.Value == "" || len(record.Value) > 255 || strings.ContainsAny(record.Value, "\"\\\r\n\x00") {
			return nil, fmt.Errorf("the TXT record %s has a text that cannot be sent", record.Name)
		}
		return libdns.TXT{Name: name, TTL: ttl, Text: record.Value}, nil
	case "CNAME":
		return libdns.CNAME{Name: name, TTL: ttl, Target: record.Value + "."}, nil
	}
	return nil, fmt.Errorf("records of type %s are not made here", record.Type)
}

func fromLibdns(rr libdns.RR, zone string) Record {
	name := rr.Name
	if !strings.HasSuffix(name, ".") {
		name = libdns.AbsoluteName(name, clean(zone))
	}
	return normal(Record{Name: name, Type: strings.ToUpper(rr.Type), Value: rr.Data})
}

// normal is the one spelling records are compared in: modules differ in capitals, last dots and quotes.
func normal(r Record) Record {
	r.Name = clean(r.Name)
	switch r.Type {
	case "A", "AAAA":
		if ip, err := netip.ParseAddr(r.Value); err == nil {
			r.Value = ip.Unmap().String()
		}
	case "CNAME":
		r.Value = clean(r.Value)
	case "TXT":
		if len(r.Value) >= 2 && r.Value[0] == '"' && r.Value[len(r.Value)-1] == '"' {
			r.Value = r.Value[1 : len(r.Value)-1]
		}
	}
	return r
}

func clean(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// Error is a company's failure without the key: modules put requests, and so keys, into their errors.
type Error struct {
	Company, Step, Detail string
	cause                 error
}

func (e *Error) Error() string {
	return e.Company + " could not " + e.Step + ": " + e.Detail
}

// Unwrap is only a timeout or a cancellation; the module's own error may hold the key.
func (e *Error) Unwrap() error { return e.cause }

// call runs one request of a module. Some ignore the context or panic on an unexpected answer, so it runs beside the caller and
// may end after it.
func (a *Account) call(ctx context.Context, step string, request func(context.Context) ([]libdns.Record, error)) ([]libdns.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	type answer struct {
		records []libdns.Record
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		defer safego.Report()
		var got answer
		defer func() {
			if p := recover(); p != nil {
				got = answer{err: fmt.Errorf("its answer could not be read: %v", p)}
			}
			done <- got
		}()
		got.records, got.err = request(ctx)
	}()
	var got answer
	select {
	case got = <-done:
	case <-ctx.Done():
		got.err = ctx.Err()
	}
	if got.err == nil {
		return got.records, nil
	}
	failure := &Error{Company: a.company.Label, Step: step, Detail: a.withoutSecrets(got.err.Error())}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(got.err, cause) {
			failure.cause = cause
		}
	}
	return nil, failure
}

func (a *Account) withoutSecrets(text string) string {
	for _, secret := range a.secrets {
		text = strings.ReplaceAll(text, secret, "***")
	}
	if len(text) > 500 {
		text = strings.ToValidUTF8(text[:500], "") + "..."
	}
	return text
}
