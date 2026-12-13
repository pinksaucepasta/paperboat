//go:build windows

package hostruntimecmd

import (
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// workClient talks to the host child's work pipe. The pipe must be owned and served by the login user of the
// root-only install record (pipeauth.DialServedBy): a pipe another account created first never gets a request.
func workClient(record statedir.Install) (*localapi.Client, error) {
	return localapi.NewClientServedBy(statedir.WorkPipe(record.SID), record.SID, 5*time.Second)
}
