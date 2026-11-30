package hostdproto

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

const (
	TypeWorkerControlRequest  Type = "worker_control_request"
	TypeWorkerControlResponse Type = "worker_control_response"
)

// WorkerControlRequest selects only the fixed runtime worker entry point.
// Native owner validates the installed artifact slot; callers cannot supply
// commands, arguments, credentials or environment.
type WorkerControlRequest struct {
	Force      bool   `json:"force,omitempty"`
	Operation  string `json:"operation"`
	WorkerID   string `json:"worker_id,omitempty"`
	Executable string `json:"executable,omitempty"`
	Version    string `json:"version,omitempty"`
	APIMin     uint16 `json:"api_min,omitempty"`
	APIMax     uint16 `json:"api_max,omitempty"`
	// Process and Item belong to "diagnostics": whose profile or drop counts (procdiag) the caller asks for.
	Process string `json:"process,omitempty"`
	Item    string `json:"item,omitempty"`
}

func (WorkerControlRequest) messageType() Type { return TypeWorkerControlRequest }
func (r WorkerControlRequest) validate() error {
	if r.Force && r.Operation != "prepare_maintenance" {
		return ErrInvalidFrame
	}
	if r.Operation != "diagnostics" && (r.Process != "" || r.Item != "") {
		return ErrInvalidFrame
	}
	switch r.Operation {
	case "diagnostics":
		if r.WorkerID != "" || r.Executable != "" || r.Version != "" || r.APIMin != 0 || r.APIMax != 0 || r.Process != procdiag.ProcessHostd && r.Process != procdiag.ProcessWorker || !procdiag.ValidItem(r.Item) {
			return ErrInvalidFrame
		}
	case "start":
		if !validWorkerID(r.WorkerID) || !filepath.IsAbs(r.Executable) || filepath.Clean(r.Executable) != r.Executable || len(r.Executable) > 4096 || strings.ContainsAny(r.Executable, "\x00\r\n") || !validVersion(r.Version) || !validRange(r.APIMin, r.APIMax) {
			return ErrInvalidFrame
		}
	case "ready", "activate", "stop":
		if !validWorkerID(r.WorkerID) || r.Executable != "" || r.Version != "" || r.APIMin != 0 || r.APIMax != 0 {
			return ErrInvalidFrame
		}
	case "stop_active", "prepare_maintenance", "abort_maintenance", "complete_maintenance", "open_ssh", OwnerStop, OwnerStart, OwnerState:
		if r.WorkerID != "" || r.Executable != "" || r.Version != "" || r.APIMin != 0 || r.APIMax != 0 {
			return ErrInvalidFrame
		}
	default:
		return ErrInvalidFrame
	}
	return nil
}

type WorkerControlResponse struct {
	Status    *Status `json:"status,omitempty"`
	Completed bool    `json:"completed"`
	// OpenSSH answers only open_ssh, so clients that never ask never see it.
	OpenSSH *int `json:"open_ssh,omitempty"`
	// Diagnostics answers only "diagnostics".
	Diagnostics *procdiag.Answer `json:"diagnostics,omitempty"`
	// OwnerStopped answers only the owner operations: whether hostd is now stopped by its owner.
	OwnerStopped *bool `json:"owner_stopped,omitempty"`
}

func (WorkerControlResponse) messageType() Type { return TypeWorkerControlResponse }
func (r WorkerControlResponse) validate() error {
	if !r.Completed || r.OpenSSH != nil && (*r.OpenSSH < 0 || r.Status != nil) || r.Diagnostics != nil && (!r.Diagnostics.Valid() || r.Status != nil || r.OpenSSH != nil) {
		return ErrInvalidFrame
	}
	if r.OwnerStopped != nil && (r.Status != nil || r.OpenSSH != nil || r.Diagnostics != nil) {
		return ErrInvalidFrame
	}
	if r.Status != nil {
		return r.Status.validate()
	}
	return nil
}

type WorkerControlHandler interface {
	HandleWorkerControl(context.Context, WorkerControlRequest) (WorkerControlResponse, error)
}
type WorkerControlClient interface {
	Request(context.Context, Message) (Message, error)
}

func ControlWorker(ctx context.Context, client WorkerControlClient, r WorkerControlRequest) (WorkerControlResponse, error) {
	response, err := client.Request(ctx, r)
	if err != nil {
		return WorkerControlResponse{}, err
	}
	v, ok := response.(*WorkerControlResponse)
	if !ok || v.validate() != nil {
		return WorkerControlResponse{}, ErrInvalidFrame
	}
	return *v, nil
}

// diagnosticsTimeout bounds answering one diagnostics request.
const diagnosticsTimeout = 5 * time.Second

// answerDiagnostics reads hostd's own item, or asks the active worker through worker. It takes no controller lock: a
// bug report must be possible while an update is stuck.
func answerDiagnostics(ctx context.Context, r WorkerControlRequest, worker func(context.Context, string) (procdiag.Answer, error)) (Message, error) {
	var answer procdiag.Answer
	var err error
	switch {
	case r.Process == procdiag.ProcessHostd:
		answer, err = procdiag.Local(r.Item)
	case worker == nil:
		err = ErrNotReady
	default:
		workerCtx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
		defer cancel()
		answer, err = worker(workerCtx, r.Item)
	}
	if err != nil {
		return nil, err
	}
	return &WorkerControlResponse{Completed: true, Diagnostics: &answer}, nil
}

// Diagnostics asks hostd for one of its own diagnostic items or one of the active worker's.
func Diagnostics(ctx context.Context, client WorkerControlClient, process, item string) (procdiag.Answer, error) {
	response, err := ControlWorker(ctx, client, WorkerControlRequest{Operation: "diagnostics", Process: process, Item: item})
	if err != nil {
		return procdiag.Answer{}, err
	}
	if response.Diagnostics == nil {
		return procdiag.Answer{}, ErrInvalidFrame
	}
	return *response.Diagnostics, nil
}
