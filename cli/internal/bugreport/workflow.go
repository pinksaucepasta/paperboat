package bugreport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"io"
	"os"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

const ResultSchemaV1 = "paperboat.bugreport/v1"

type Local interface {
	RecordBugreportMarker(context.Context, string) error
	CreateBugreport(context.Context) (diagnostics.Bundle, error)
}

type Server interface {
	CreateDiagnosticUploadIntent(context.Context, string, api.DiagnosticUploadIntentRequest) (api.DiagnosticUploadIntent, error)
	UploadDiagnosticBundle(context.Context, api.DiagnosticUploadIntent, io.Reader, int64) error
	CompleteDiagnosticUploadIntent(context.Context, string) (api.DiagnosticUploadIntent, error)
}

type Options struct {
	Record       bool
	Upload       bool
	Input        io.Reader
	Prompt       io.Writer
	Local        Local
	Server       Server
	BeforeUpload func(Result) error
}

type Result struct {
	Schema              string    `json:"schema"`
	BundleCreated       bool      `json:"bundle_created"`
	CorrelationID       string    `json:"correlation_id,omitempty"`
	BundlePath          string    `json:"bundle_path,omitempty"`
	Bytes               int64     `json:"bytes,omitempty"`
	SHA256              string    `json:"sha256,omitempty"`
	Categories          []string  `json:"categories,omitempty"`
	CreatedAt           time.Time `json:"created_at,omitempty"`
	Recorded            bool      `json:"recorded"`
	Uploaded            bool      `json:"uploaded"`
	ServerCorrelationID string    `json:"server_correlation_id,omitempty"`
	Next                string    `json:"next,omitempty"` // Recipient.Next of an uploaded report
	Error               *Failure  `json:"error,omitempty"`
}

type Failure struct {
	Code             string `json:"code"`
	Stage            string `json:"stage"`
	Message          string `json:"message"`
	SupportReference string `json:"support_reference,omitempty"`
}

func (r Result) Validate() error {
	if r.Schema != ResultSchemaV1 || r.Uploaded != (r.ServerCorrelationID != "") || r.Uploaded && !r.BundleCreated {
		return errors.New("invalid bugreport result")
	}
	if r.BundleCreated {
		if !supportref.Valid(r.CorrelationID) || r.BundlePath == "" || r.Bytes < 1 || r.Bytes > diagnostics.MaximumBundleBytes || len(r.SHA256) != 64 || !slices.Equal(r.Categories, []string{"manifest", "recent_events", "redacted_events", "status"}) || r.CreatedAt.IsZero() || r.CreatedAt.Location() != time.UTC {
			return errors.New("invalid bugreport bundle result")
		}
	} else if r.CorrelationID != "" || r.BundlePath != "" || r.Bytes != 0 || r.SHA256 != "" || len(r.Categories) != 0 || !r.CreatedAt.IsZero() || r.Uploaded {
		return errors.New("bundle fields are present without a bundle")
	}
	if r.Error != nil && (r.Error.Code == "" || r.Error.Stage == "" || r.Error.Message == "" || len(r.Error.Code) > 64 || len(r.Error.Stage) > 128 || len(r.Error.Message) > 512) {
		return errors.New("invalid bugreport failure")
	}
	if r.Error != nil && r.Error.SupportReference != "" && !supportref.Valid(r.Error.SupportReference) {
		return errors.New("invalid bugreport support reference")
	}
	return nil
}

type StageError struct {
	Stage  string
	Result Result
	Err    error
}

func (e *StageError) Error() string {
	if e == nil {
		return "diagnostic workflow failed; retry `pb bugreport`"
	}
	if e.Stage == "close local bundle" && e.Result.Uploaded {
		return "diagnostic upload completed; closing the local bundle failed"
	}
	switch e.Stage {
	case "start reproduction recording", "create local bundle", "open local bundle", "close local bundle", "hash local bundle", "finish reproduction recording", "display upload categories", "authorize upload", "upload bundle", "finalize upload":
		return e.Stage + " failed; retry `pb bugreport`"
	default:
		return "diagnostic workflow failed; retry `pb bugreport`"
	}
}
func (e *StageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *StageError) DiagnosticStage() string {
	if e == nil {
		return "command"
	}
	switch e.Stage {
	case "start reproduction recording", "finish reproduction recording":
		return "local_gateway"
	case "create local bundle", "open local bundle", "close local bundle", "hash local bundle":
		return "diagnostic_storage"
	case "authorize upload", "finalize upload":
		return "control_request"
	case "upload bundle":
		return "delivery"
	default:
		return "command"
	}
}

func (*StageError) DiagnosticCode() string { return "command_failed" }

func Run(ctx context.Context, options Options) (result Result, resultErr error) {
	result = Result{Schema: ResultSchemaV1}
	if ctx == nil || options.Local == nil || options.Input == nil || options.Prompt == nil || options.Upload && options.Server == nil {
		return result, errors.New("invalid bugreport workflow")
	}
	markerErr := error(nil)
	stopTracing := func() {}
	if options.Record {
		if options.Upload { // --local records without tracing: nothing leaves, nothing extra is sent
			stopTracing = errorreport.StartRecording(supportref.FromContext(ctx))
		}
		defer stopTracing() // every exit path; a killed pb lets the window lapse (recording.go)
		if err := options.Local.RecordBugreportMarker(ctx, "start"); err != nil {
			return result, &StageError{Stage: "start reproduction recording", Result: result, Err: err}
		}
		_, promptErr := fmt.Fprintln(options.Prompt, "Reproduce the issue, then press Enter to finish recording.")
		readErr := promptErr
		if readErr == nil {
			readErr = waitForLine(ctx, options.Input)
		}
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		endErr := options.Local.RecordBugreportMarker(endCtx, "end")
		cancel()
		stopTracing()
		markerErr = errors.Join(readErr, endErr)
		result.Recorded = markerErr == nil
	}
	bundle, err := options.Local.CreateBugreport(ctx)
	if err != nil {
		return result, &StageError{Stage: "create local bundle", Result: result, Err: errors.Join(markerErr, err)}
	}
	result.BundleCreated, result.CorrelationID, result.BundlePath, result.Bytes, result.Categories, result.CreatedAt = true, bundle.Correlation, bundle.Path, bundle.Bytes, slices.Clone(bundle.Categories), bundle.CreatedAt
	file, err := openExactBundle(bundle)
	if err != nil {
		return result, &StageError{Stage: "open local bundle", Result: result, Err: errors.Join(markerErr, err)}
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			cleanup := &StageError{Stage: "close local bundle", Result: result, Err: closeErr}
			if resultErr == nil {
				resultErr = cleanup
			} else {
				resultErr = errors.Join(resultErr, cleanup)
			}
		}
	}()
	hash := sha256.New()
	hashedBytes, hashErr := io.Copy(hash, io.LimitReader(file, bundle.Bytes+1))
	if hashErr != nil || hashedBytes != bundle.Bytes {
		if hashErr == nil {
			hashErr = errors.New("local diagnostic bundle changed while hashing")
		}
		return result, &StageError{Stage: "hash local bundle", Result: result, Err: errors.Join(markerErr, hashErr)}
	}
	result.SHA256 = hex.EncodeToString(hash.Sum(nil))
	if markerErr != nil {
		return result, &StageError{Stage: "finish reproduction recording", Result: result, Err: markerErr}
	}
	if !options.Upload {
		return result, nil
	}
	if options.BeforeUpload != nil {
		if err := options.BeforeUpload(result); err != nil {
			return result, &StageError{Stage: "display upload categories", Result: result, Err: err}
		}
	}
	operationKey, err := randomOperationKey()
	if err != nil {
		return result, &StageError{Stage: "authorize upload", Result: result, Err: err}
	}
	intent, err := options.Server.CreateDiagnosticUploadIntent(ctx, operationKey, api.DiagnosticUploadIntentRequest{Schema: api.DiagnosticUploadIntentRequestSchemaV1, CorrelationID: result.CorrelationID, Bytes: result.Bytes, SHA256: result.SHA256, Categories: slices.Clone(result.Categories), FailureReferences: slices.Clone(bundle.FailureReferences)})
	if err != nil {
		return result, &StageError{Stage: "authorize upload", Result: result, Err: err}
	}
	if intent.CorrelationID != result.CorrelationID {
		return result, &StageError{Stage: "authorize upload", Result: result, Err: errors.New("server correlation does not match the local bundle")}
	}
	if intent.State == "pending" {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return result, &StageError{Stage: "upload bundle", Result: result, Err: err}
		}
		if err := options.Server.UploadDiagnosticBundle(ctx, intent, file, result.Bytes); err != nil {
			return result, &StageError{Stage: "upload bundle", Result: result, Err: err}
		}
	}
	completed, err := options.Server.CompleteDiagnosticUploadIntent(ctx, intent.IntentID)
	if err != nil {
		return result, &StageError{Stage: "finalize upload", Result: result, Err: err}
	}
	if completed.CorrelationID != result.CorrelationID || completed.State != "uploaded" {
		return result, &StageError{Stage: "finalize upload", Result: result, Err: errors.New("server returned a mismatched diagnostic upload completion")}
	}
	result.Uploaded, result.ServerCorrelationID = true, completed.CorrelationID
	return result, nil
}

func openExactBundle(bundle diagnostics.Bundle) (*os.File, error) {
	if bundle.Validate() != nil {
		return nil, errors.New("local daemon returned an invalid bundle")
	}
	pathInfo, err := os.Lstat(bundle.Path)
	if err != nil {
		return nil, err
	}
	safe, probeErr := checkBundleFile(bundle.Path, pathInfo)
	if probeErr != nil || !safe || pathInfo.Size() != bundle.Bytes {
		return nil, errors.Join(errors.New("local diagnostic bundle is unsafe or changed"), probeErr)
	}
	file, err := os.Open(bundle.Path)
	if err != nil {
		return nil, err
	}
	fileInfo, err := file.Stat()
	if err != nil || !os.SameFile(pathInfo, fileInfo) || fileInfo.Size() != bundle.Bytes {
		closeErr := file.Close()
		return nil, errors.Join(errors.New("local diagnostic bundle changed while opening"), err, closeErr)
	}
	return file, nil
}

func randomOperationKey() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "operation_" + id.String(), nil
}
