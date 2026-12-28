package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// telemetryNotifyTimeout bounds telling the daemon. Best effort: the choice is saved, a daemon that is not
// running reads it at its next start, and a running one re-reads it on its next 30 s sampler tick anyway.
const telemetryNotifyTimeout = 2 * time.Second

func notifyDaemonTelemetry(ctx context.Context) {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return
	}
	if client, err := localapi.NewClient(paths.SocketPath, telemetryNotifyTimeout); err == nil {
		_ = client.RefreshTelemetry(ctx)
	}
}

// telemetryLine is the line `pb status` and `pb doctor` print about automatic crash reports and
// anonymous failure counts.
func telemetryLine() string {
	on, source := errorreport.ReportingChoice()
	state := "off"
	if on {
		state = "on"
	}
	if on && errorreport.Current().OwnServer() {
		return "Telemetry: on (reports go to your own server, not to Paperboat; turn off with pb config set telemetry off)"
	}
	switch source {
	case "env":
		return fmt.Sprintf("Telemetry: %s (set by PB_TELEMETRY or PB_SENTRY_ENABLED)", state)
	case "config":
		return fmt.Sprintf("Telemetry: %s (pb config set telemetry)", state)
	case "other_server":
		return "Telemetry: off (this computer uses Paperboat's server and another one)"
	case "unknown_server":
		return "Telemetry: off (no server is set up on this computer yet; turn on with pb config set telemetry on)"
	case "unavailable":
		return "Telemetry: off (not included in this build)"
	}
	return fmt.Sprintf("Telemetry: %s (default; turn off with pb config set telemetry off)", state)
}

func writeTelemetryLine(output io.Writer) { fmt.Fprintln(output, telemetryLine()) }

// writeDoctorTelemetry adds, when telemetry is off, that support can only work from what the user sends.
func writeDoctorTelemetry(output io.Writer) {
	writeTelemetryLine(output)
	if on, source := errorreport.ReportingChoice(); !on && source != "unavailable" {
		fmt.Fprintln(output, "  Support is best-effort: no crash reports or failure counts are sent. Run pb bugreport to send support the details.")
	}
}

// configSetTelemetry stores on, off or default; notifyDaemonTelemetry then applies it to the running daemon.
func configSetTelemetry(cfg *config.Config, value string) error {
	switch value {
	case "on", "off":
		cfg.Diagnostics.Telemetry = value
	case "default":
		cfg.Diagnostics.Telemetry = ""
	default:
		return localArgumentError("telemetry must be on, off or default")
	}
	return nil
}

// writeReportRefusal says so when the error tracker refused what the daemon last sent it (a quota used up, a key it no
// longer accepts): without it a refused tracker looks like a machine with nothing to report. Nothing is printed when the
// daemon is not running, an older one cannot answer, or its exports are accepted.
func writeReportRefusal(ctx context.Context, output io.Writer) {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return
	}
	client, err := localapi.NewClient(paths.SocketPath, telemetryNotifyTimeout)
	if err != nil {
		return
	}
	report, err := client.ReportingDrops(ctx)
	if err != nil {
		return
	}
	for _, drops := range []*procdiag.Drops{report.Daemon, report.Hostd, report.Worker} {
		if drops != nil && drops.ExportRefused != "" {
			fmt.Fprintf(output, "Error reports refused: %s. Paperboat is not receiving this computer's failure reports; they stay in local diagnostics; pb bugreport sends them when you run it.\n", strings.Replace(drops.ExportRefused, ":", " ", 1))
			return
		}
	}
}
