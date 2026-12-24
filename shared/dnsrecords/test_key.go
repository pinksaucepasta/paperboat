package dnsrecords

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// How long a company may take until it lists what it just did.
var settleWait, settlePoll = 30 * time.Second, 2 * time.Second

// ErrLosesRecords means that the company's module removed records of the owner. They were added again.
var ErrLosesRecords = errors.New("this DNS company removed other records of the domain")

// TestKey does with the key all that Paperboat will do with it, at names made up for the test below domain: a wildcard address and
// two certificate records at one name are added, read and deleted. It also checks that every other record of the zone stays.
func (a *Account) TestKey(ctx context.Context, zone, domain string) (err error) {
	var random [6]byte
	if _, err = rand.Read(random[:]); err != nil {
		return err
	}
	base := "pb-test-" + hex.EncodeToString(random[:]) + "." + clean(domain)
	address := Record{Name: "*." + base, Type: "A", Value: "192.0.2.1"}
	first := Record{Name: "_acme-challenge." + base, Type: "TXT", Value: "paperboat-test-1-" + hex.EncodeToString(random[:])}
	second := first
	second.Value = strings.Replace(first.Value, "test-1", "test-2", 1)

	before, err := a.list(ctx, zone)
	if err != nil {
		return err
	}
	defer func() {
		after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*callTimeout)
		defer cancel()
		err = errors.Join(err, a.endTest(after, zone, before, []Record{address, first, second}))
	}()
	for _, record := range []Record{address, first, second} {
		if err = a.Add(ctx, zone, record); err != nil {
			return err
		}
	}
	if err = a.settle(ctx, zone, "list the records it added", func(now []Record) bool {
		return slices.Contains(now, address) && slices.Contains(now, first) && slices.Contains(now, second)
	}); err != nil {
		return err
	}
	if err = a.Delete(ctx, zone, first); err != nil {
		return err
	}
	return a.settle(ctx, zone, "delete one of two records of a name", func(now []Record) bool {
		return !slices.Contains(now, first) && slices.Contains(now, second)
	})
}

// endTest deletes what the test made and puts back what the company lost meanwhile.
func (a *Account) endTest(ctx context.Context, zone string, before, made []Record) error {
	var failed []error
	for _, record := range made {
		if err := a.Delete(ctx, zone, record); err != nil {
			failed = append(failed, fmt.Errorf("delete the test record %s %s by hand: %w", record.Type, record.Name, err))
		}
	}
	if len(failed) == 0 {
		failed = append(failed, a.settle(ctx, zone, "delete the test records", func(now []Record) bool {
			return !slices.ContainsFunc(made, func(r Record) bool { return slices.Contains(now, r) })
		}))
	}
	now, err := a.list(ctx, zone)
	if err != nil {
		return errors.Join(append(failed, err)...)
	}
	for _, r := range before {
		// Only the types this package can add; a company may change its own SOA and NS records on every write.
		if (r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" || r.Type == "TXT") && !slices.Contains(now, r) {
			failed = append(failed, fmt.Errorf("%w: %s %s", ErrLosesRecords, r.Type, r.Name), a.Add(ctx, zone, r))
		}
	}
	return errors.Join(failed...)
}

func (a *Account) settle(ctx context.Context, zone, step string, done func([]Record) bool) error {
	ctx, cancel := context.WithTimeout(ctx, settleWait)
	defer cancel()
	for {
		now, err := a.list(ctx, zone)
		if err != nil {
			return err
		}
		if done(now) {
			return nil
		}
		select {
		case <-ctx.Done():
			return &Error{Company: a.company.Label, Step: step, Detail: "the zone " + zone + " does not show it", cause: ctx.Err()}
		case <-time.After(settlePoll):
		}
	}
}
