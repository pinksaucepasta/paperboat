package reporting

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// IsReportTest reports whether args (without the program name) ask only for the -report-test self check.
func IsReportTest(args []string) bool {
	return len(args) > 0 && (args[0] == "-report-test" || args[0] == "--report-test")
}

// ReportTest sends exactly one error event through the normal reporter, waits for the SDK to finish the send,
// prints the support reference and the outcome to out, and returns the process exit code: 0 when the event was
// delivered, non-zero when reporting is disabled or the send failed, was dropped or timed out. It reads no
// deployment configuration and never prints the DSN. ReportTest closes the reporter.
func (r *Reporter) ReportTest(ctx context.Context, out io.Writer) int {
	if r == nil || !r.enabled || r.client == nil {
		fmt.Fprintln(out, "report-test: not delivered: error reporting is disabled (no usable DSN)")
		return 3
	}
	fault := r.CaptureFailure(ctx, "report_test", errors.New("report test"))
	reference := fault.SupportReference
	if reference == "" {
		reference = "unavailable"
	}
	fmt.Fprintf(out, "report-test: support reference %s\n", reference)
	r.CloseContext(ctx)
	status, httpFailures, dropped := r.FlushStatus(), r.SDKHTTPFailures(), r.SDKSubmissionsDropped()
	if fault.SupportReference == "" || r.sent.Load() == 0 || status != "drained" || httpFailures != 0 || dropped != 0 {
		fmt.Fprintf(out, "report-test: not delivered: flush_status=%s sdk_http_failures=%d sdk_submissions_dropped=%d\n", status, httpFailures, dropped)
		return 1
	}
	fmt.Fprintln(out, "report-test: delivered")
	return 0
}
