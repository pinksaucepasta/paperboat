package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/spf13/cobra"
)

var (
	// These sentinels let callers and tests branch on a stable failure class
	// without depending on the human-readable detail appended to the error.
	ErrPreviewInvalidTarget           = errors.New("invalid temporary tunnel target")
	ErrPreviewInvalidDuration         = errors.New("invalid temporary tunnel duration")
	ErrPreviewCarrierUnavailable      = errors.New("temporary tunnel carrier unavailable")
	ErrPreviewMachineNotConfigured    = errors.New("temporary tunnel machine is not configured")
	ErrPreviewOwnerSessionUnavailable = errors.New("temporary tunnel owner session unavailable")
)

// previewCarrierFactory is the narrow runtime composition seam. TRK-10 owns
// the foreground session lifecycle and TRK-14 owns carrier implementations;
// the CLI must not invent a fake ready state when the runtime has not attached
// a production carrier yet.
type previewCarrierFactory func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error)

func productionPreviewClient(command *cobra.Command) (*api.Client, error) {
	return backendClient(actionContext(command, nil))
}

type previewFailureError struct {
	message string
	causes  []error
}

func (e previewFailureError) Error() string { return e.message }

func (e previewFailureError) Unwrap() []error { return e.causes }

func previewFailure(message string, causes ...error) error {
	filtered := make([]error, 0, len(causes))
	for _, cause := range causes {
		if cause != nil {
			filtered = append(filtered, cause)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	// A lone server answer stays the one cause of the failure, so the command reports it (team_limit, forbidden)
	// instead of a generic failure; with a sibling cause the failure stays unexpected.
	var refusal *api.APIError
	if len(filtered) == 1 && errors.As(filtered[0], &refusal) {
		return fmt.Errorf("%s: %w", message, filtered[0])
	}
	return previewFailureError{message: message, causes: filtered}
}

// onlyCause reports whether every leaf of err is target, so a refusal never
// hides an independent cleanup failure joined beside it.
func onlyCause(err, target error) bool {
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		children := wrapped.Unwrap()
		found := false
		for _, child := range children {
			if child == nil {
				continue
			}
			if !onlyCause(child, target) {
				return false
			}
			found = true
		}
		return found
	case interface{ Unwrap() error }:
		return wrapped.Unwrap() != nil && onlyCause(wrapped.Unwrap(), target)
	}
	return errors.Is(err, target)
}

func closePreviewCarrier(ctx context.Context, carrier tunnellease.Carrier, primary error) error {
	if carrier == nil {
		return primary
	}
	closeErr := carrier.Close(context.WithoutCancel(ctx))
	if closeErr == nil {
		return primary
	}
	if primary == nil {
		return previewFailure("temporary tunnel carrier cleanup failed", closeErr)
	}
	return previewFailure("temporary tunnel setup failed and carrier cleanup was incomplete", primary, closeErr)
}

const (
	previewMaximumTTL = 24 * time.Hour
	// previewUntilStoppedTTL is the deadline of a background temporary tunnel started without --ttl:
	// like `tailscale serve --bg` it runs until `pb preview stop` (the ceiling only bounds the lease).
	previewUntilStoppedTTL = tunnellease.BackgroundLeaseMaximumTTL
)

func newProductionPreviewCarrier(ctx context.Context, target tunnellease.LeaseTarget, machineID, ownerSessionID string) (tunnellease.Carrier, error) {
	if ctx == nil {
		return nil, previewFailure(ErrPreviewMachineNotConfigured.Error(), ErrPreviewMachineNotConfigured)
	}
	// The stable host runtime owns the authenticated data carrier. A CLI
	// process only observes the server lease after hostd's DispatchManager has
	// accepted the matching dispatch, so it can never create a competing
	// carrier for the same machine identity.
	_ = target
	_ = ownerSessionID
	stateRoot, err := previewRuntimeStateRoot()
	if err != nil {
		return nil, previewFailure(ErrPreviewMachineNotConfigured.Error(), ErrPreviewMachineNotConfigured, err)
	}
	store, err := runtimeIdentityStore()
	if err != nil {
		return nil, previewFailure(ErrPreviewMachineNotConfigured.Error(), ErrPreviewMachineNotConfigured, err)
	}
	registration, err := store.Registration()
	if err != nil || registration.ServerURL == "" || registration.MachineID != machineID {
		if err == nil {
			err = errors.New("registered machine does not match selected machine")
		}
		return nil, previewFailure(ErrPreviewMachineNotConfigured.Error(), ErrPreviewMachineNotConfigured, err)
	}
	auth, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: registration.ServerURL, StateRoot: stateRoot})
	if err != nil {
		return nil, previewFailure(ErrPreviewMachineNotConfigured.Error(), ErrPreviewMachineNotConfigured, err)
	}
	carrier, err := tunnellease.NewLeaseObserverCarrier(tunnellease.LeaseObserverCarrierConfig{MachineAuth: auth})
	if err != nil {
		return nil, previewFailure(ErrPreviewCarrierUnavailable.Error(), ErrPreviewCarrierUnavailable, err)
	}
	return carrier, nil
}

func previewRuntimeStateRoot() (string, error) {
	stateRoot := statedir.UserOverride("PAPERBOAT_RUNTIME_STATE_ROOT")
	if stateRoot == "" {
		var err error
		stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(stateRoot) {
		return "", errors.New("runtime state root must be absolute")
	}
	return stateRoot, nil
}

func newProductionPreviewOwnerSessionClient() (*tunnellease.LocalOwnerSessionClient, error) {
	listen, token, err := readLocalRuntimeEndpoint()
	if err != nil {
		return nil, previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, err)
	}
	client, err := tunnellease.NewLocalOwnerSessionClient("http://"+listen, token, nil)
	if err != nil {
		return nil, previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, err)
	}
	return client, nil
}

var errLocalRuntimeDescriptorInvalid = errors.New("local runtime descriptor is invalid")

// readLocalRuntimeEndpoint reads the running hostd's loopback control address and token, the one way temporary tunnel owner
// sessions and private tunnel access reach it.
func readLocalRuntimeEndpoint() (listenAddress, token string, err error) {
	stateRoot, err := previewRuntimeStateRoot()
	if err != nil {
		return "", "", err
	}
	data, err := readRuntimeStateFile(filepath.Join(stateRoot, "runtime", "worker-local.json"), 4096)
	if err != nil {
		return "", "", err
	}
	var local struct {
		Schema        string `json:"schema"`
		ListenAddress string `json:"listen_address"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&local); err != nil {
		return "", "", err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF || local.Schema != "paperboat.worker-local/v1" {
		return "", "", errors.Join(errLocalRuntimeDescriptorInvalid, err)
	}
	host, portText, err := net.SplitHostPort(local.ListenAddress)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		return "", "", errors.Join(errLocalRuntimeDescriptorInvalid, err)
	}
	if port, err := strconv.ParseUint(portText, 10, 16); err != nil || port == 0 {
		return "", "", errors.Join(errLocalRuntimeDescriptorInvalid, err)
	}
	raw, err := readRuntimeStateFile(filepath.Join(stateRoot, "runtime", "local-control-token"), 1024)
	if err != nil {
		return "", "", err
	}
	token = strings.TrimSpace(string(raw))
	clear(raw)
	if token == "" {
		return "", "", errLocalRuntimeDescriptorInvalid
	}
	return local.ListenAddress, token, nil
}
