package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// pb service start/stop/restart send exactly their admin operation and report its failure unmasked; status asks
// paperboatd and reports what it answered.
func TestServiceJSONReportsActualOperationAndPropagatesFailure(t *testing.T) {
	originalDo, originalCall := adminDo, adminCall
	t.Cleanup(func() { adminDo, adminCall = originalDo, originalCall })
	ops := map[string]adminapi.Op{"start": adminapi.OpOnline, "stop": adminapi.OpOffline, "restart": adminapi.OpRestartHost, "status": adminapi.OpStatus}
	for action, op := range ops {
		for _, fail := range []bool{false, true} {
			var called adminapi.Op
			failure := error(nil)
			if fail {
				failure = errors.New("service refused")
			}
			fake := func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
				if request.Op != adminapi.OpStatus || op == adminapi.OpStatus { // start and restart then poll the status
					called = request.Op
				}
				result, _ := json.Marshal(adminapi.Status{Online: true, HostRunning: true, HostReady: true, LoginUser: "alice"})
				return adminapi.Response{OK: failure == nil, Result: result}, failure
			}
			adminDo, adminCall = fake, fake
			command := ServiceCommand()
			var stdout, stderr bytes.Buffer
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			command.SilenceErrors = true
			command.SilenceUsage = true
			command.SetArgs([]string{action, "--json"})
			err := command.ExecuteContext(t.Context())
			if called != op {
				t.Fatalf("%s sent %q, want %q", action, called, op)
			}
			if fail {
				if !errors.Is(err, failure) || stdout.Len() != 0 {
					t.Fatalf("%s masked failure: %v %q", action, err, stdout.String())
				}
				continue
			}
			var value struct {
				Schema string         `json:"schema_version"`
				OK     bool           `json:"ok"`
				Data   map[string]any `json:"data"`
			}
			if err != nil || json.Unmarshal(stdout.Bytes(), &value) != nil || !value.OK || value.Schema != "1.0" || value.Data["service"] != daemonServiceName || stderr.Len() != 0 {
				t.Fatalf("%s result: %v %q %q", action, err, stdout.String(), stderr.String())
			}
			if action == "status" && (value.Data["status"] != "running" || value.Data["message"] != "online and ready" || value.Data["login_user"] != "alice") {
				t.Fatalf("status projection: %v", value.Data)
			}
		}
	}
}

func TestServiceStatusWithoutTheServiceSaysNotRunning(t *testing.T) {
	originalCall := adminCall
	t.Cleanup(func() { adminCall = originalCall })
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}
	command := ServiceCommand()
	var stdout bytes.Buffer
	command.SetOut(&stdout)
	command.SetArgs([]string{"status"})
	if err := command.ExecuteContext(t.Context()); err != nil || !bytes.Contains(stdout.Bytes(), []byte("not running")) {
		t.Fatalf("got %v %q", err, stdout.String())
	}
}

type jsonFailWriter struct{}

func (jsonFailWriter) Write([]byte) (int, error) { return 0, errors.New("closed output") }
func TestDaemonJSONOutputWriteFailure(t *testing.T) {
	command := &cobra.Command{}
	command.Flags().Bool("json", true, "")
	command.SetOut(jsonFailWriter{})
	if err := writeDaemonCommandResult(command, map[string]bool{"completed": true}, "done"); err == nil {
		t.Fatal("discarded write failure")
	}
}
