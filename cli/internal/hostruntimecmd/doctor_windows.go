//go:build windows

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// runDoctor prints paperboatd's status: the service answers, and its host and sessions children.
func runDoctor(ctx context.Context, _ []string, stdout, _ io.Writer) error {
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	var status adminapi.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Paperboat %s for %s: online=%t host_running=%t host_ready=%t sessions=%t\n", status.Version, status.LoginUser, status.Online, status.HostRunning, status.HostReady, status.Sessions)
	return err
}
