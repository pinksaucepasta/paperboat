package envinject

import (
	"context"
	"errors"
	"net"
	"sync"
)

// LaunchNoticePending says managed values were not applied to a launch because
// their delivery is pending or unavailable. The launch itself still runs.
const LaunchNoticePending = "environment_pending"

// LaunchNoticeUndeliverable says delivery was attempted and failed, which a pending delivery is not.
const LaunchNoticeUndeliverable = "environment_undeliverable"

// LaunchNoticeOffline says the launch was admitted from the host's own rules while Paperboat was unreachable, so
// managed ENV could not be delivered: it needs Paperboat online.
const LaunchNoticeOffline = "environment_offline"

// LaunchNoticeHeld says Paperboat did not answer and the launch got the last ENV it gave this host.
const LaunchNoticeHeld = "environment_held"

// OfflineNotice is the notice a launch admitted offline reports in place of a pending delivery.
func OfflineNotice(codes []string) []string {
	out := make([]string, 0, len(codes))
	for _, code := range codes {
		if code == LaunchNoticePending {
			code = LaunchNoticeOffline
		}
		out = append(out, code)
	}
	return out
}

// LaunchNoticeFor names the notice for an ENV delivery failure: pending when the target has not
// received its environment yet, offline when Paperboat could not be reached (ENV needs it online),
// undeliverable when delivery itself failed.
func LaunchNoticeFor(err error) string {
	if errors.Is(err, ErrNotReady) {
		return LaunchNoticePending
	}
	var network net.Error
	if errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) {
		return LaunchNoticeOffline
	}
	return LaunchNoticeUndeliverable
}

type launchNoticeKey struct{}

// LaunchNotices collects what a launch learned about managed ENV so the caller
// can tell the user once, without failing the launch.
type LaunchNotices struct {
	mu    sync.Mutex
	codes []string
}

// WithLaunchNotices attaches a collector to one launch operation.
func WithLaunchNotices(ctx context.Context) (context.Context, *LaunchNotices) {
	notices := &LaunchNotices{}
	return context.WithValue(ctx, launchNoticeKey{}, notices), notices
}

// NoteLaunch records a notice on the launch's collector when it has one.
func NoteLaunch(ctx context.Context, code string) {
	notices, _ := ctx.Value(launchNoticeKey{}).(*LaunchNotices)
	if notices == nil {
		return
	}
	notices.mu.Lock()
	defer notices.mu.Unlock()
	for _, existing := range notices.codes {
		if existing == code {
			return
		}
	}
	notices.codes = append(notices.codes, code)
}

// Codes returns the recorded notice codes in the order they were noted.
func (n *LaunchNotices) Codes() []string {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.codes...)
}

// Undeliverable reports whether err only says managed ENV could not be delivered.
func Undeliverable(err error) bool {
	var delivery *DeliveryError
	return errors.As(err, &delivery) || errors.Is(err, ErrNotReady)
}
