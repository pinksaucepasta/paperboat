//go:build linux || darwin

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// When the update state cannot be read because nothing answers, `pb update status` says so and names the command that
// starts paperboatd.
func TestUpdateStatusNamesTheServiceThatIsNotAnswering(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	escalator := adminclient.Escalator{Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}}
	adminDo = escalator.Do
	command := &cobra.Command{Use: "status"}
	command.Flags().Bool("json", false, "")
	command.SetContext(t.Context())

	err := actionUpdateStatus(command, nil)
	if err == nil {
		t.Fatal("status succeeded without a service")
	}
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "service is not running") || !strings.Contains(message, "`"+adminclient.StartCommand+"`") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
	if result := classifyCLIJSONError(err); !strings.Contains(result.Message, "service is not running") {
		t.Fatalf("json = %+v", result)
	}
}
