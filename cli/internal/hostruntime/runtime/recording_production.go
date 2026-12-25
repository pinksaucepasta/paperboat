//go:build darwin || linux || windows

package runtime

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/externalhttp"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/offlineaudit"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordingcontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

// productionRecordingControl builds the team recordings controller: the policy from Paperboat with
// the machine's credential, kept under the runtime state, and reports through the audit queue.
func productionRecordingControl(controlURL *url.URL, stateRoot string, transport http.RoundTripper, tokens *enrollment.RenewingTokenSource, operationID func() (string, error), events *machineevents.Hub, audit *offlineaudit.Queue) func(session.Service, execprocess.Service) (*recordingcontrol.Controller, error) {
	return func(sessions session.Service, executions execprocess.Service) (*recordingcontrol.Controller, error) {
		policies, err := recordingcontrol.OpenPolicyStore(filepath.Join(stateRoot, "runtime", "recording-key-policy.json"))
		if err != nil {
			return nil, err
		}
		fetcher := &recordingcontrol.Fetcher{ServerURL: strings.TrimSuffix(controlURL.String(), "/"),
			Client: &http.Client{Transport: errorreport.TransportOperation(transport, controlURL.String(), "recording_policy"), CheckRedirect: rejectRuntimePolicyRedirect},
			Tokens: tokens, Proofs: enrollment.ProofSource{StateRoot: stateRoot}, OperationID: operationID}
		// Segments go to the team's own bucket, a host the control transport does not speak to.
		bucket := &http.Client{Transport: externalhttp.Transport(), CheckRedirect: rejectRuntimePolicyRedirect}
		return recordingcontrol.New(recordingcontrol.Config{Sessions: sessions, Executions: executions, Policies: policies, Fetch: fetcher.Fetch,
			Archive: fetcher, Put: recordingcontrol.PutObject(bucket),
			Events: events.Subscribe(machineevents.TopicRecordingPolicy), Audit: audit,
			LedgerPath: filepath.Join(stateRoot, "runtime", "recording-reports.json")})
	}
}
