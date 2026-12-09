//go:build windows

package hostruntimecmd

import (
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// workClient talks to the host child's work pipe. TODO(l9-p6): check the pipe server is the login user's process.
func workClient(statedir.Install) (*localapi.Client, error) {
	return localapi.NewClient(statedir.WorkPipe, 5*time.Second)
}
