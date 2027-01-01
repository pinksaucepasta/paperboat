//go:build linux

package appcore

import "testing"

func TestAShownFailureThatIsNotSentIsKeptForABugreport(t *testing.T) {
	c := testCore(t)
	c.report("inbox", failure("refused", "The machine refused it.", nil))
	for _, event := range c.diagnosticsRecorder().Recent() {
		if event.Code == "shown_failure" && event.Fields["code"] == "refused" && event.Fields["stage"] == "inbox" {
			return
		}
	}
	t.Fatalf("not recorded: %v", c.diagnosticsRecorder().Recent())
}
