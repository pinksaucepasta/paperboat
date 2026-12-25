//go:build linux

package mobile

import (
	"context"
	"time"
)

// Files sent to this phone while the app is closed: the server wakes the app through Google Play services
// (server/internal/phonewake), and Android's part (notify/Wake.kt) keeps it running until they are here.

// wakeBudget is how long a woken phone tries to reach the server before the app may be stopped again.
const wakeBudget = 45 * time.Second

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

// pushAddress tells the server the address Google Play services gave this app.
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
	go c.untilDone(func(ctx context.Context) error { return c.reportDevice(ctx, s, reported) })
	return nil, nil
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
