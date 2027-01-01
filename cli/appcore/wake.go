//go:build linux

package appcore

import (
	"context"
	"time"
)

// Files sent to this phone while the app is closed: the server wakes the app through Google Play services
// (server/internal/phonewake), and Android's part (notify/Wake.kt) keeps it running until they are here.

// wakeBudget is how long a woken phone tries to reach the server before the app may be stopped again.
const wakeBudget = 45 * time.Second

// pushReportBudget is within the time Android gives the broadcast that brings the address.
const pushReportBudget = 8 * time.Second

// pushKey is what the app registers with at Google Play services; empty when the server wakes no phones.
func (c *Core) pushKey(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"key": configuration.PushPublicKey}, nil
}

// pushAddress tells the server the address Google Play services gave this app for that server's key. It answers once the
// server has it, or after one failed try, which goes on in the background: Android may stop a closed app after the answer.
func (c *Core) pushAddress(a arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	device := c.device.Load()
	if device == nil || a.str("address") == "" {
		return nil, failure("invalid_request", "This phone has no address yet.", nil)
	}
	reported := *device
	reported.PushAddress = a.str("address")
	c.push.Store(&reported)
	report := func(ctx context.Context) error {
		c.mu.Lock()
		over := c.session != s
		c.mu.Unlock()
		if over || c.push.Load() != &reported { // signed out, or a newer address
			return nil
		}
		client, err := c.client(s)
		if err != nil {
			return err
		}
		configuration, err := client.ClientConfiguration(ctx)
		if err != nil {
			return err
		}
		if configuration.PushPublicKey != a.str("key") {
			return nil // of the server the app used before
		}
		return c.reportDevice(ctx, s, reported)
	}
	ctx, cancel := context.WithTimeout(c.lifetime, pushReportBudget)
	defer cancel()
	if report(ctx) != nil {
		go c.untilDone(report)
	}
	return nil, nil
}

// askForPushAddress tells the app the server has no address to wake it at, so it registers with the push service again
// (notify/Wake.kt). A phone that cannot register (no Play services, no network) is asked ever less often.
func (c *Core) askForPushAddress() {
	c.mu.Lock()
	now := time.Now()
	ask := !now.Before(c.pushAgain)
	if ask {
		c.pushAgain = now.Add(min(time.Minute<<c.pushAsked, time.Hour))
		c.pushAsked = min(c.pushAsked+1, 6)
	}
	c.mu.Unlock()
	if ask {
		c.emit("push.missing", map[string]any{})
	}
}

// pushWake looks for files at once and returns when what waits is being collected (the transfers event says so).
func (c *Core) pushWake(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, wakeBudget)
	defer cancel()
	s.receiver.lookNow(ctx)
	return nil, nil
}

// lookNow makes the loop list what waits and returns once it did, the loop ended or ctx is over.
func (r *receiver) lookNow(ctx context.Context) {
	done := make(chan struct{})
	select {
	case r.look <- done:
	case <-r.done:
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-done:
	case <-r.done:
	case <-ctx.Done():
	}
}
