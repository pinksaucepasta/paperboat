package reporting

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// RequiredEnv says the deployment expects this process to report. pbh sets it on the relay and edge containers of
// Paperboat-managed global nodes; self-hosted and development setups leave it unset and may run without reporting.
const RequiredEnv = "PAPERBOAT_REPORTING_REQUIRED"

// UnconfiguredReason is the readiness reason of a process that must report and cannot.
const UnconfiguredReason = "reporting_unconfigured"

// UnconfiguredLogInterval is how often such a process logs it again.
const UnconfiguredLogInterval = 5 * time.Minute

// Required reports whether RequiredEnv is on. A value that is not a boolean counts as on: a typo must not silence it.
func Required() bool {
	value := strings.TrimSpace(os.Getenv(RequiredEnv))
	if value == "" {
		return false
	}
	required, err := strconv.ParseBool(value)
	return err != nil || required
}

// Enabled reports whether this reporter sends to Sentry: false without a usable DSN.
func (r *Reporter) Enabled() bool { return r != nil && r.enabled }

// Unconfigured reports that the deployment expects reporting and there is none.
func (r *Reporter) Unconfigured() bool { return Required() && !r.Enabled() }

// LogUnconfigured logs an Error at once and then every interval until ctx ends, while the process is Unconfigured;
// otherwise it returns at once. It never logs the DSN. Run it on its own goroutine.
func (r *Reporter) LogUnconfigured(ctx context.Context, logger *slog.Logger, component string, interval time.Duration) {
	if !r.Unconfigured() {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		logger.Error(UnconfiguredReason, "component", component, "detail", "error reporting is required here but no usable Sentry DSN is configured")
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
