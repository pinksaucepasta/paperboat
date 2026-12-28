package dnsrecords

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// How long a company may take until it lists what it just did.
var settleWait, settlePoll = 30 * time.Second, 2 * time.Second

// TestKey does with the key all that Paperboat will do with it, at names made up for the test below domain: a wildcard address and
// two certificate records at one name are added, read and deleted. It touches no other name.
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

	var made []Record
	read := false
	defer func() {
		a.sayWhatToChange(clean(zone), read, err)
		after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*callTimeout)
		defer cancel()
		err = errors.Join(err, a.endTest(after, zone, made))
	}()
	// Listed first, so that a refusal later is known to be about changing.
	if _, err = a.list(ctx, zone); err != nil {
		return err
	}
	read = true
	for _, record := range []Record{address, first, second} {
		made = append(made, record)
		if err = a.Add(ctx, zone, record); err != nil {
			var refused *Error
			if errors.As(err, &refused) && !refused.Lost {
				made = made[:len(made)-1] // a refused key cannot delete it either
			}
			return err
		}
	}
	if err = a.settle(ctx, zone, "list the records it added", func(now []Record) bool {
		return slices.Contains(now, address) && slices.Contains(now, first) && slices.Contains(now, second)
	}); err != nil {
		return err
	}
	if err = a.Delete(ctx, zone, first, []Record{second}); err != nil {
		return err
	}
	if err = a.settle(ctx, zone, "delete one of two records of a name", func(now []Record) bool {
		return !slices.Contains(now, first) && slices.Contains(now, second)
	}); err == nil {
		made = []Record{address, second}
	}
	return err
}

// sayWhatToChange words a refusal of the test by what the key had done by then: read says it listed the zone. A company that
// cannot be reached, is too slow or limits requests keeps its own words.
func (a *Account) sayWhatToChange(zone string, read bool, err error) {
	var e *Error
	if !errors.As(err, &e) || e.cause != nil {
		return
	}
	denied := e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden || e.code == "AccessDenied"
	wrongKey := e.code == "InvalidClientTokenId" || e.code == "SignatureDoesNotMatch"
	switch {
	case read && denied:
		e.change = "The key can read " + zone + " but not change it. Allow it to edit DNS records."
	case read && e.unexplained:
		e.change = "The key can read " + zone + ", but " + e.Company + " did not take a change. Check that it may edit DNS records."
	case read:
	case wrongKey || e.Status == http.StatusBadRequest || e.Status == http.StatusUnauthorized:
		e.change = e.Company + " did not accept this key. Copy it again, it may be cut off or expired."
	case e.code == "AccessDenied" || e.Status == http.StatusNotFound || e.answered:
		e.change = "The key works but cannot see " + zone + ". Give it access to this domain."
	case e.Status == http.StatusForbidden || e.unexplained:
		e.change = e.Company + " refused the key or did not show " + zone + ". Check that the key is whole and may access this domain."
	}
}

// endTest deletes what the test made.
func (a *Account) endTest(ctx context.Context, zone string, made []Record) error {
	if len(made) == 0 {
		return nil
	}
	var failed []error
	for i, record := range made {
		if err := a.Delete(ctx, zone, record, made[i+1:]); err != nil {
			failed = append(failed, fmt.Errorf("could not delete the test record %s %s; delete it at your DNS company: %w", record.Type, record.Name, err))
		}
	}
	if len(failed) != 0 {
		return errors.Join(failed...)
	}
	return a.settle(ctx, zone, "delete the test records", func(now []Record) bool {
		return !slices.ContainsFunc(made, func(r Record) bool { return slices.Contains(now, r) })
	})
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
			return &Error{Company: a.company.Label, Step: step, reason: "the zone " + zone + " does not show it yet; try again in a few minutes", cause: ctx.Err()}
		case <-time.After(settlePoll):
		}
	}
}
