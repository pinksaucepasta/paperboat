// Package reportcause registers pbh's own failures with shared/reporting.
package reportcause

import "github.com/pinksaucepasta/paperboat/shared/reporting"

func init() {
	reporting.Register(reporting.Extension{
		Definitions: map[string]reporting.Definition{
			"selfhost_command":     {Operation: "service_lifecycle", Stage: "selfhost", Name: "selfhost_failed", Code: "selfhost_command_failed"},
			"selfhost_child":       {Operation: "service_lifecycle", Stage: "selfhost", Name: "selfhost_failed", Code: "selfhost_child_failed"},
			"selfhost_certificate": {Operation: "dependency_health", Stage: "selfhost", Name: "selfhost_failed", Code: "selfhost_certificate_failed"},
			"selfhost_claim":       {Operation: "service_lifecycle", Stage: "selfhost", Name: "selfhost_failed", Code: "selfhost_claim_failed"},
		},
		Codes:  []string{"selfhost_command_failed", "selfhost_child_failed", "selfhost_certificate_failed", "selfhost_claim_failed"},
		Stages: map[string]string{"selfhost": "selfhost_failed"},
	})
}
