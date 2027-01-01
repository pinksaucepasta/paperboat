// Package reportcause classifies the relay's own typed errors for shared/reporting.
package reportcause

import (
	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/nodelifecycle"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func init() {
	reporting.Register(reporting.Extension{
		Definitions: map[string]reporting.Definition{
			"relay_lease": {Operation: "control_reconcile", Stage: "relay_lease", Name: "%s_lease_failed", Code: "relay_lease_failed"},
			"relay_mesh":  {Operation: "dependency_health", Stage: "relay_mesh", Name: "%s_mesh_link_failed", Code: "relay_mesh_failed"},
		},
		Codes:    []string{"relay_lease_failed", "relay_mesh_failed"},
		Causes:   []string{"authority_unavailable", "authority_rejected", "authorization_rejected", "protocol_rejected", "capacity_exhausted", "authority_expired", "relay_draining", "relay_closed"},
		Stages:   map[string]string{"relay_lease": "%s_lease_failed", "relay_mesh": "%s_mesh_link_failed"},
		Classify: classify,
		Metrics:  Metrics(),
	})
}

// Metrics are the numbers the relay sends with its reports (docs/metrics.json lists them).
func Metrics() []reporting.Metric {
	gauge := sentry.MetricTypeGauge
	outcomes := map[string][]string{"outcome": {"success", "rejected"}}
	return []reporting.Metric{
		{Name: "paperboat_relay_sessions", Kind: gauge},
		{Name: "paperboat_relay_shared_keys", Kind: gauge},
		{Name: "paperboat_relay_refusals_total_snapshot", Kind: gauge, Labels: map[string][]string{"reason": derpquic.RefusalReasonNames[:]}},
		{Name: "paperboat_relay_drops_total_snapshot", Kind: gauge, Labels: map[string][]string{"reason": derpquic.DropReasonNames[:]}},
		{Name: "paperboat_relay_admissions_total_snapshot", Kind: gauge, Labels: outcomes},
		{Name: "paperboat_relay_packets_total_snapshot", Kind: gauge, Labels: map[string][]string{"outcome": {"forwarded", "dropped"}}},
	}
}

func classify(err error) (string, int) {
	switch {
	case reporting.SameError(err, nodelifecycle.ErrFenced):
		return "authority_rejected", 85
	case reporting.SameError(err, nodelifecycle.ErrControl):
		return "authority_unavailable", 40
	case reporting.SameError(err, derpquic.ErrAdmission):
		return "authorization_rejected", 83
	case reporting.SameError(err, derpquic.ErrProtocol):
		return "protocol_rejected", 83
	case reporting.SameError(err, derpquic.ErrOverload):
		return "capacity_exhausted", 83
	case reporting.SameError(err, derpquic.ErrDraining):
		return "relay_draining", 82
	case reporting.SameError(err, derpquic.ErrExpired):
		return "authority_expired", 83
	case reporting.SameError(err, derpquic.ErrClosed):
		return "relay_closed", 82
	}
	if typed, ok := err.(*derpquic.Error); ok {
		switch typed.Code {
		case 1:
			return "authorization_rejected", 83
		case 2:
			return "protocol_rejected", 83
		case 3:
			return "capacity_exhausted", 83
		case 4:
			return "authority_expired", 83
		}
	}
	return "", 0
}
