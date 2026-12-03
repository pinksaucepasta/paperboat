package hostruntimecmd

import (
	"context"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// runElevatedStep shows one live step (spinner with elapsed seconds, "still waiting" lines off a terminal) while the
// elevated helper runs. The UAC prompt is its own secure desktop, so the console can keep spinning; the bridge's own
// "still working" lines stay off while the step reports progress.
func runElevatedStep(ctx context.Context, w io.Writer, text string, action string, payload any, executable string) error {
	step := newPairStep(w, text)
	step.spin()
	restore := elevation.SuppressProgress()
	err := elevation.RunRuntimeService(ctx, executable, action, payload)
	restore()
	step.end(err == nil)
	return err
}
