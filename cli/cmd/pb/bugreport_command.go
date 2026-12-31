package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	bugreportpkg "github.com/pinksaucepasta/paperboat/cli/internal/bugreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
)

func bugreportCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "bugreport",
		Short: "Upload a redacted diagnostic bundle and print its support reference",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			jsonOutput, _ := command.Flags().GetBool("json")
			record, _ := command.Flags().GetBool("record")
			local, _ := command.Flags().GetBool("local")
			localClient, _, err := localDaemonSnapshot(command, installDependenciesOf(command.Context()).installService)
			if err != nil {
				return fmt.Errorf("start local Paperboat daemon: %w", explainNoLocalService(configPathFlag(command), err))
			}
			var server bugreportpkg.Server
			var remote *refreshingBugreportServer
			if !local {
				ctx := actionContext(command, nil)
				d, depErr := buildDeps(ctx)
				if depErr == nil {
					remote, depErr = newRefreshingBugreportServer(d.cfg.ServerURL, d.auth)
					server = remote
				}
				if depErr != nil {
					return fmt.Errorf("cannot upload the bug report: %w; run `pb bugreport --local` to keep a bundle on this computer", depErr)
				}
			}
			promptOutput := command.ErrOrStderr()
			endUpload := func(bool) {}
			beforeUpload := func(bugreportpkg.Result) error {
				endUpload = hostruntimecmd.StartWaitStep(command.ErrOrStderr(), "Uploading the redacted bundle...")
				return nil
			}
			if jsonOutput {
				promptOutput = io.Discard
				beforeUpload = func(bugreportpkg.Result) error { return nil }
			}
			result, runErr := bugreportpkg.Run(command.Context(), bugreportpkg.Options{
				Record: record, Upload: !local, Input: command.InOrStdin(), Prompt: promptOutput,
				Local: localClient, Server: server,
				BeforeUpload: beforeUpload,
			})
			endUpload(runErr == nil)
			if jsonOutput {
				if runErr != nil {
					result.Error = bugreportJSONFailure(runErr, result)
					result.Error.SupportReference = supportref.FromContext(command.Context())
					var refused *api.APIError
					if errors.As(runErr, &refused) && supportref.Valid(refused.SupportReference) {
						result.Error.SupportReference = refused.SupportReference
					}
				}
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetEscapeHTML(false)
				if encodeErr := encoder.Encode(result); encodeErr != nil {
					return encodeErr
				}
				if runErr != nil {
					return presentedCommandFailure{cause: runErr}
				}
				return nil
			}
			if runErr != nil {
				if result.BundleCreated {
					return fmt.Errorf("%w; local bundle remains at %s", runErr, result.BundlePath)
				}
				return runErr
			}
			var to bugreportRecipient
			if result.Uploaded {
				to = remote.recipient(command.Context())
			}
			writeBugreportResult(command.OutOrStdout(), result, to)
			return nil
		},
	}
	command.Flags().Bool("record", false, "record while you reproduce the issue, then upload (traces this computer meanwhile)")
	command.Flags().Bool("local", false, "keep the bundle on this computer: send nothing, trace nothing")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

type refreshingBugreportServer struct {
	serverURL string
	auth      config.AuthSource
	client    *api.Client
}

func newRefreshingBugreportServer(serverURL string, auth config.AuthSource) (*refreshingBugreportServer, error) {
	credential, err := auth.Credential()
	if err != nil {
		return nil, err
	}
	return &refreshingBugreportServer{serverURL: serverURL, auth: auth, client: api.New(serverURL, credential, nil)}, nil
}

func (s *refreshingBugreportServer) refresh() (bool, error) {
	refresher, ok := s.auth.(interface {
		Refresh() (config.Credential, error)
	})
	if !ok {
		return false, nil
	}
	credential, err := refresher.Refresh()
	if err != nil {
		return false, err
	}
	s.client = api.New(s.serverURL, credential, nil)
	return true, nil
}

func (s *refreshingBugreportServer) CreateDiagnosticUploadIntent(ctx context.Context, key string, request api.DiagnosticUploadIntentRequest) (api.DiagnosticUploadIntent, error) {
	result, err := s.client.CreateDiagnosticUploadIntent(ctx, key, request)
	if errors.Is(err, api.ErrUnauthenticated) {
		refreshed, refreshErr := s.refresh()
		if refreshErr != nil {
			return result, refreshErr
		}
		if refreshed {
			return s.client.CreateDiagnosticUploadIntent(ctx, key, request)
		}
	}
	return result, err
}

func (s *refreshingBugreportServer) UploadDiagnosticBundle(ctx context.Context, intent api.DiagnosticUploadIntent, content io.Reader, bytes int64) error {
	return s.client.UploadDiagnosticBundle(ctx, intent, content, bytes)
}

func (s *refreshingBugreportServer) CompleteDiagnosticUploadIntent(ctx context.Context, intentID string) (api.DiagnosticUploadIntent, error) {
	result, err := s.client.CompleteDiagnosticUploadIntent(ctx, intentID)
	if errors.Is(err, api.ErrUnauthenticated) {
		refreshed, refreshErr := s.refresh()
		if refreshErr != nil {
			return result, refreshErr
		}
		if refreshed {
			return s.client.CompleteDiagnosticUploadIntent(ctx, intentID)
		}
	}
	return result, err
}

// bugreportRecipient is who gets an uploaded report: the server's support address, or its own admin when it has none.
type bugreportRecipient struct {
	server, email string
	known         bool // the server said whether it has a support address
}

func (s *refreshingBugreportServer) recipient(ctx context.Context) bugreportRecipient {
	to := bugreportRecipient{server: s.serverURL}
	if server, err := url.Parse(s.serverURL); err == nil && server.Host != "" {
		to.server = server.Host
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The report has arrived already, so a failure here only makes the next step less exact.
	if configuration, err := s.client.ClientConfiguration(ctx); err == nil {
		to.email, to.known = configuration.SupportEmail, true
	}
	return to
}

func writeBugreportResult(output io.Writer, result bugreportpkg.Result, to bugreportRecipient) {
	if result.Uploaded {
		fmt.Fprintf(output, "Support reference: %s\n", result.ServerCorrelationID)
		fmt.Fprintf(output, "Sent to %s with secrets removed: %s (%d bytes).\n", to.server, strings.Join(result.Categories, ", "), result.Bytes)
		switch {
		case to.email != "":
			fmt.Fprintf(output, "Next: write to %s, say what went wrong and include the reference.\n", to.email)
		case to.known:
			fmt.Fprintf(output, "Next: tell the admin of %s what went wrong and give them the reference. They can download the report in the admin panel.\n", to.server)
		default:
			fmt.Fprintln(output, "Next: contact support, say what went wrong and include the reference.")
		}
		return
	}
	fmt.Fprintf(output, "Bundle: %s\n", result.BundlePath)
	fmt.Fprintf(output, "Categories: %s\n", strings.Join(result.Categories, ", "))
	fmt.Fprintf(output, "Size: %d bytes\n", result.Bytes)
}

func bugreportJSONFailure(err error, result bugreportpkg.Result) *bugreportpkg.Failure {
	stage := "bugreport"
	var stageErr *bugreportpkg.StageError
	if errors.As(err, &stageErr) {
		stage = stageErr.Stage
	}
	code, message := "bugreport_failed", "The diagnostic bundle could not be created."
	if result.Uploaded {
		code, message = "bugreport_cleanup_failed", "The redacted bundle was uploaded; closing the local bundle failed. The local copy was preserved."
	} else if result.BundleCreated {
		code, message = "bugreport_upload_failed", "Could not upload the bug report; the saved bundle is still on this computer. Try again when online."
	}
	return &bugreportpkg.Failure{Code: code, Stage: stage, Message: message}
}
