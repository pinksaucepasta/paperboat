package logging

import "testing"

func TestRecordsFromReportingPackagesAreRecognised(t *testing.T) {
	for function, own := range map[string]bool{
		"github.com/pinksaucepasta/paperboat/shared/reporting.(*Reporter).report":                      true,
		"github.com/pinksaucepasta/paperboat/shared/logging.(*Bridge).send":                            true,
		"github.com/getsentry/sentry-go.(*HTTPTransport).worker":                                       true,
		"github.com/getsentry/sentry-go/internal/telemetry.(*Processor).run":                           true,
		"github.com/pinksaucepasta/paperboat/shared/reporting_test.TestSomething":                      false,
		"github.com/pinksaucepasta/paperboat/shared/logging_test.TestSomething":                        false,
		"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp.(*requestLifecycle).reportFailure": false,
		"main.serve": false,
	} {
		if reportingItself(function) != own {
			t.Errorf("reportingItself(%q) = %v", function, !own)
		}
	}
}
