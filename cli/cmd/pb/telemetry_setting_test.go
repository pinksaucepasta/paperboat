package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestConfigSetTelemetry(t *testing.T) {
	cfg := &config.Config{}
	for value, want := range map[string]string{"off": "off", "on": "on", "default": ""} {
		if err := configSetTelemetry(cfg, value); err != nil || cfg.Diagnostics.Telemetry != want {
			t.Fatalf("%s: got %q err %v", value, cfg.Diagnostics.Telemetry, err)
		}
	}
	if err := configSetTelemetry(cfg, "maybe"); err == nil {
		t.Fatal("invalid value accepted")
	}
	t.Setenv("PB_TELEMETRY", "0")
	if line := telemetryLine(); !strings.Contains(line, "off") || !strings.Contains(line, "PB_TELEMETRY") {
		t.Fatalf("line = %q", line)
	}
}
