package main

import (
	"github.com/pinksaucepasta/paperboat/relay/internal/reportcause"
	"github.com/pinksaucepasta/paperboat/shared/metrics/schema"
)

func main() { schema.Main(buildMetrics, nil) }

// buildMetrics lists what the relay sends with its reports; they are all gauges.
func buildMetrics() ([]schema.Metric, error) {
	var out []schema.Metric
	for _, metric := range reportcause.Metrics() {
		out = append(out, schema.Metric{Name: metric.Name, Kind: string(metric.Kind), Labels: metric.Labels})
	}
	return out, nil
}
