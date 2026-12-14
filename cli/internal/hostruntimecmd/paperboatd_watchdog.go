package hostruntimecmd

import (
	"context"
	"fmt"
	"time"
)

// watchdogNotifier is service.ProcessNotifier's watchdog half (a test seam).
type watchdogNotifier interface {
	WatchdogInterval() time.Duration
	Watchdog() error
}

// startWatchdog pings systemd (paperboatd.service sets WatchdogSec) every WatchdogInterval until ctx ends, so a
// hung paperboatd is restarted, not only a crashed one. Nothing runs without a watchdog (user mode, a container).
func (d *paperboatd) startWatchdog(start func(string, func(context.Context) error)) {
	notifier, err := d.newWatchdog()
	if err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: reading systemd's watchdog settings failed:", err)
		return
	}
	if notifier == nil || notifier.WatchdogInterval() <= 0 {
		return
	}
	start("systemd watchdog", func(ctx context.Context) error {
		ticker := time.NewTicker(notifier.WatchdogInterval())
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				// A missed ping is retried at the next tick: systemd allows several intervals.
				if err := notifier.Watchdog(); err != nil {
					fmt.Fprintln(d.stderr, "paperboatd: telling systemd the service is alive failed:", err)
				}
			}
		}
	})
}
