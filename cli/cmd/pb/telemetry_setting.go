package main

import (
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// telemetryLine is the line `pb status` and `pb doctor` print about automatic crash reports and
// anonymous failure counts.
func telemetryLine() string {
	on, source := errorreport.ReportingChoice()
	state := "off"
	if on {
		state = "on"
	}
	switch source {
	case "env":
		return fmt.Sprintf("Telemetry: %s (set by PB_TELEMETRY or PB_SENTRY_ENABLED)", state)
	case "config":
		return fmt.Sprintf("Telemetry: %s (pb config set telemetry)", state)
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
		fmt.Fprintln(output, "  Support is best-effort: no crash reports or failure counts reach Paperboat. Attach the output of pb bugreport to support requests.")
	}
}

// configSetTelemetry stores on, off or default. The daemon reads it when it starts, so the change
// reaches it on its next restart.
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
