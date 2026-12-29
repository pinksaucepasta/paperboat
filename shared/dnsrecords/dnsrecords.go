// Package dnsrecords adds, reads and deletes DNS records at the company that holds a domain, through the libdns modules
// (companies.go). It never replaces records: some modules lose others then (headscale does the same, hscontrol/dns/provider.go).
// Who made a record is the caller's to know; the server keeps its own list.
package dnsrecords

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/digitalocean/godo"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/libdns/cloudflare"
	"github.com/libdns/libdns"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

type Company = companies.Company

type provider interface {
	libdns.RecordGetter
	libdns.RecordAppender
	libdns.RecordDeleter
}

// Record is an A, AAAA, CNAME or TXT record. Name is the whole name without the last dot.
type Record struct {
	Name, Type, Value string
}

const (
	callTimeout = 60 * time.Second // some companies need several requests for one record
	ttlSeconds  = 60
)

// Account is one key at one company.
type Account struct {
	company  Company
	provider provider
}

// Open checks the settings and prepares the account; it sends nothing. client carries the requests of Cloudflare, the only
// module that takes one (nil is the default client). The others use their own: only callTimeout bounds those.
func Open(company string, settings map[string]string, client *http.Client) (*Account, error) {
	c, values, err := companies.Check(company, settings)
	if err != nil {
		return nil, err
	}
	a := &Account{company: c}
	if c.Name == "route53" { // its module ends the whole program when this fails
		if _, err := config.LoadDefaultConfig(context.Background()); err != nil {
			return nil, fmt.Errorf("%w: the AWS configuration of this machine cannot be read; check ~/.aws and the AWS environment variables", companies.ErrSettings)
		}
	}
	if c.Name == "googleclouddns" { // its module reads the key from a file only
		if values["gcp_application_default"], err = secretFile(values["gcp_application_default"]); err != nil {
			return nil, err
		}
	}
	a.provider = openers[c.Name](values)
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

// WritesWholeZone reports whether two changes of one zone at the same time lose one of them.
func (a *Account) WritesWholeZone() bool { return a.company.WholeZone }

type listedName struct{}

// oneName makes Cloudflare list one name instead of the whole zone, and notes the status of its answers.
type oneName struct{ client *http.Client }

func (o oneName) Do(request *http.Request) (*http.Response, error) {
	name, _ := request.Context().Value(listedName{}).(string)
	if query := request.URL.Query(); name != "" && request.Method == http.MethodGet && query.Has("page") {
		query.Set("name", name)
		request.URL.RawQuery = query.Encode()
	}
	status, _ := request.Context().Value(answerStatus{}).(*atomic.Int32)
	if status == nil {
		return o.client.Do(request)
	}
	status.Store(0)
	response, err := o.client.Do(request)
	if err == nil {
		status.Store(int32(response.StatusCode))
	}
	return response, err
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

// ErrOthersRecords means that the name also has records the caller did not make, and nothing was deleted.
var ErrOthersRecords = errors.New("the name also has records that Paperboat did not make")

// Delete deletes exactly this record. Some modules delete every record of the name and type (Porkbun, GoDaddy). So, except where
// the module was read, all of those must be the caller's: record itself, or in others, the ones the caller made there and still
// needs. Of others, what went too is added again; a record of somebody else makes it ErrOthersRecords instead. Two callers must not
// change one name at the same time.
func (a *Account) Delete(ctx context.Context, zone string, record Record, others []Record) error {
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
	if a.company.ExactDelete {
		return remove()
	}
	record = normal(record)
	before, err := a.List(ctx, zone, record.Name)
	if err != nil || !slices.Contains(before, record) {
		return err
	}
	before = slices.DeleteFunc(before, func(r Record) bool { return r.Type != record.Type })
	var needed []Record
	for _, r := range before {
		switch {
		case r == record:
		case slices.ContainsFunc(others, func(o Record) bool { return normal(o) == r }):
			needed = append(needed, r)
		default:
			return fmt.Errorf("%w: %s %s", ErrOthersRecords, record.Type, record.Name)
		}
	}
	err = remove()
	if err == nil && len(needed) == 0 {
		return nil
	}
	// Also when the caller gave up: the others may be gone by now.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*callTimeout)
	defer cancel()
	now, listErr := a.List(ctx, zone, record.Name)
	if listErr != nil {
		return errors.Join(err, listErr)
	}
	if !slices.Contains(now, record) {
		err = nil // it is gone all the same
	}
	failed := []error{err}
	for _, r := range needed {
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
	ttl := time.Duration(max(ttlSeconds, a.company.MinTTL)) * time.Second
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

// Error is a company's failure in our own words. Modules put requests and answers, and so keys, into their errors, in more spellings
// than anybody can mask: their text ends here and goes nowhere, also not into a log.
type Error struct {
	Company, Step string
	Status        int  // the HTTP status that refused it; 0 is not known
	Lost          bool // the step may have been done all the same: no usable answer came, or the module does not say what came
	reason        string
	cause         error
	code          string // AWS's name of the refusal; compared, never shown
	unexplained   bool   // the module failed and nothing says why
	answered      bool   // and the company had answered 200: an empty list of zones
	change        string // what to change, said instead of the step and the reason (TestKey)
}

func (e *Error) Error() string {
	if e.change != "" {
		return e.change
	}
	return e.Company + " could not " + e.Step + ": " + e.reason
}

// Unwrap is only a timeout or a cancellation.
func (e *Error) Unwrap() error { return e.cause }

var errUnreadable = errors.New("unreadable answer")

func (a *Account) failure(step string, status int, err error) *Error {
	failure := &Error{Company: a.company.Label, Step: step}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			failure.cause = cause
		}
	}
	var answer interface{ HTTPStatusCode() int } // AWS
	if errors.As(err, &answer) {
		status = answer.HTTPStatusCode()
	}
	var digitalOcean *godo.ErrorResponse
	if errors.As(err, &digitalOcean) && digitalOcean.Response != nil {
		status = digitalOcean.Response.StatusCode
	}
	var hetznerError hcloud.Error
	if errors.As(err, &hetznerError) && hetznerError.Response() != nil {
		status = hetznerError.Response().StatusCode
	}
	var aws interface{ ErrorCode() string }
	if errors.As(err, &aws) {
		failure.code = aws.ErrorCode()
	}
	failure.Lost = status < 400 || status >= 500 || status == http.StatusRequestTimeout
	if status >= 400 {
		failure.Status, failure.reason = status, statusReason(status)
		return failure
	}
	var network net.Error
	switch {
	case failure.cause == context.Canceled:
		failure.reason = "it was stopped"
	case failure.cause != nil:
		failure.reason = "it did not answer in time"
	case errors.Is(err, errUnreadable):
		failure.reason = "no usable answer came"
	case errors.As(err, &network):
		failure.reason = "it could not be reached; check the network"
	default:
		failure.reason = "it refused, or no usable answer came; check the key and what it may do"
		failure.unexplained, failure.answered = true, status == http.StatusOK
	}
	return failure
}

func statusReason(status int) string {
	words := "it answered with an error"
	switch status {
	case http.StatusBadRequest: // Cloudflare answers a mistyped token with it
		words = "it did not accept the key; check that it is whole"
	case http.StatusUnauthorized, http.StatusForbidden:
		words = "the key was refused, or may not edit DNS records"
	case http.StatusNotFound:
		words = "the domain or account was not found"
	case http.StatusTooManyRequests:
		words = "too many requests; try again in a few minutes"
	}
	return fmt.Sprintf("%s (HTTP status %d)", words, status)
}

type answerStatus struct{}

// call runs one request of a module. Some ignore the context or panic on an unexpected answer, so it runs beside the caller and
// may end after it.
func (a *Account) call(ctx context.Context, step string, request func(context.Context) ([]libdns.Record, error)) ([]libdns.Record, error) {
	quietModules()
	var status atomic.Int32
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, answerStatus{}, &status), callTimeout)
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
			if recover() != nil {
				got = answer{err: errUnreadable}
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
	if got.err != nil {
		return nil, a.failure(step, int(status.Load()), got.err)
	}
	return got.records, nil
}
