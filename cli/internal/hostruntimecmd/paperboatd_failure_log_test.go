package hostruntimecmd

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// A paperboatd that fails to start leaves the whole cause in its log (on Windows root\logs\paperboatd.log, the
// platform's output), not only an exit code or the error's type names.
func TestPaperboatdStartFailureLogNamesTheCause(t *testing.T) {
	t.Cleanup(errorreport.Install(nil))
	var log bytes.Buffer
	reportPaperboatdFailure(t.Context(), &log, fmt.Errorf("validate updater installation binding: %w", errors.New("invalid Windows updater configuration")))
	if !strings.HasPrefix(log.String(), "paperboatd: validate updater installation binding: invalid Windows updater configuration\n") {
		t.Fatalf("paperboatd log lacks the cause: %q", log.String())
	}
}
