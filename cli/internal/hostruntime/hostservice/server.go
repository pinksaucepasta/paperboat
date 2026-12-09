//go:build darwin || linux

package hostservice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

const (
	ProtocolV1 = "paperboat.host-service/v1"
	AllowSleep = "allow_sleep"
	KeepAwake  = "keep_awake"
)

var (
	ErrInvalidConfig  = errors.New("invalid host-service configuration")
	ErrInvalidRequest = errors.New("invalid host-service request")
	ErrPeerDenied     = errors.New("host-service request did not come from the host child")
	ErrStalePolicy    = errors.New("availability policy version is stale")
)

type Request struct {
	Schema    string                    `json:"schema"`
	Operation string                    `json:"operation"`
	Mode      string                    `json:"mode,omitempty"`
	Version   int64                     `json:"version,omitempty"`
	Artifact  *bootstrap.ArtifactTarget `json:"artifact,omitempty"`
}

type Response struct {
	Schema             string    `json:"schema"`
	Status             string    `json:"status"`
	DesiredMode        string    `json:"desired_mode"`
	DesiredVersion     int64     `json:"desired_version"`
	ObservedMode       string    `json:"observed_mode,omitempty"`
	ObservedVersion    int64     `json:"observed_version,omitempty"`
	ObservedAt         time.Time `json:"observed_at,omitempty"`
	ErrorCode          string    `json:"error_code,omitempty"`
	HostServiceVersion string    `json:"host_service_version"`
	Scope              string    `json:"scope"`
	UpdateRollbacks    uint64    `json:"update_rollbacks"`
	UpdateHealth       string    `json:"update_health"`
}

type State struct {
	Schema          string    `json:"schema"`
	DesiredMode     string    `json:"desired_mode"`
	DesiredVersion  int64     `json:"desired_version"`
	ObservedMode    string    `json:"observed_mode,omitempty"`
	ObservedVersion int64     `json:"observed_version,omitempty"`
	ObservedAt      time.Time `json:"observed_at,omitempty"`
	Status          string    `json:"status"`
	ErrorCode       string    `json:"error_code,omitempty"`
}

type Applier interface {
	Apply(context.Context, string) error
	Close(context.Context) error
}

// Config is paperboatd's keep-awake state: where the policy is remembered and the platform applier.
type Config struct {
	StatePath string
	Applier   Applier
	Now       func() time.Time
	Version   string
}

// Server is paperboatd's keep-awake request handler. Requests reach it only on connections the host child hands
// over the channel paperboatd gave it at start (ServeHandoff): no socket on disk, no peer check, nothing another
// account can reach.
type Server struct {
	config Config
	mu     sync.Mutex
	state  State
}

func New(config Config) (*Server, error) {
	if !filepath.IsAbs(config.StatePath) || config.Applier == nil || config.Version == "" {
		return nil, ErrInvalidConfig
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	server := &Server{config: config, state: State{Schema: ProtocolV1, DesiredMode: KeepAwake, Status: "pending"}}
	if err := server.load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return server, nil
}

// Start applies the remembered policy (keep_awake until the server says otherwise) when paperboatd starts.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	mode, version := s.state.DesiredMode, s.state.DesiredVersion
	s.mu.Unlock()
	if mode != KeepAwake {
		return nil
	}
	return s.apply(ctx, mode, version)
}

// Close releases whatever the applier holds (the inhibitor, the power assertion).
func (s *Server) Close(ctx context.Context) error { return s.config.Applier.Close(ctx) }

// ServeConn answers one request on a connection the host child handed over, then closes it.
func (s *Server) ServeConn(ctx context.Context, connection net.Conn) {
	serveErr := s.serveContext(ctx, connection)
	closeErr := connection.Close()
	if isPeerClosedError(closeErr) {
		closeErr = nil
	}
	observeUnexpected(ctx, "service", "lifecycle", "service_failed", errors.Join(serveErr, closeErr))
}

func (s *Server) serveContext(ctx context.Context, connection net.Conn) error {
	requestCtx, cancelRequest := context.WithTimeout(ctx, 5*time.Second)
	defer cancelRequest()
	deadline, _ := requestCtx.Deadline()
	_ = connection.SetDeadline(deadline)
	reader := bufio.NewReaderSize(io.LimitReader(connection, (16<<10)+1), (16<<10)+1)
	body, err := reader.ReadBytes('\n')
	if err != nil || len(body) == 0 || len(body) > 16<<10 {
		return s.respond(connection, s.errorResponse("invalid_request"))
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return s.respond(connection, s.errorResponse("invalid_request"))
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || request.Schema != ProtocolV1 {
		return s.respond(connection, s.errorResponse("invalid_request"))
	}
	if request.Operation == "diagnostics" {
		if request.Mode != "" || request.Version != 0 || request.Artifact != nil {
			return s.respond(connection, s.errorResponse("invalid_request"))
		}
		s.mu.Lock()
		current := s.state
		s.mu.Unlock()
		return s.respond(connection, s.response(current))
	}
	if request.Operation != "apply_availability" || request.Artifact != nil || !validMode(request.Mode) || request.Version < 0 {
		return s.respond(connection, s.errorResponse("invalid_request"))
	}
	s.mu.Lock()
	current := s.state
	s.mu.Unlock()
	if stalePolicy(request.Mode, request.Version, current) {
		return s.respond(connection, s.errorResponse("stale_policy"))
	}
	if request.Version == current.DesiredVersion && request.Mode == current.DesiredMode && current.Status == "applied" {
		return s.respond(connection, s.response(current))
	}
	err = s.apply(requestCtx, request.Mode, request.Version)
	s.mu.Lock()
	result := s.state
	s.mu.Unlock()
	if err != nil {
		captureUnexpected(requestCtx, "service", "reconciliation", "availability_apply_failed", err)
		return s.respond(connection, s.response(result))
	}
	return s.respond(connection, s.response(result))
}

func (s *Server) apply(ctx context.Context, mode string, version int64) error {
	s.mu.Lock()
	s.state.DesiredMode, s.state.DesiredVersion, s.state.Status, s.state.ErrorCode = mode, version, "pending", ""
	if err := s.persistLocked(); err != nil {
		s.state.Status, s.state.ErrorCode = "error", "availability_apply_failed"
		s.mu.Unlock()
		return failAt("diagnostic_storage", "diagnostic_storage_unavailable", err)
	}
	s.mu.Unlock()
	err := s.config.Applier.Apply(ctx, mode)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.state.ObservedMode, s.state.ObservedVersion = mode, version
		s.state.ObservedAt, s.state.Status, s.state.ErrorCode = s.config.Now().UTC(), "error", "availability_apply_failed"
		return failAt("reconciliation", "availability_apply_failed", errors.Join(err, s.persistLocked()))
	}
	s.state.ObservedMode, s.state.ObservedVersion = mode, version
	s.state.ObservedAt, s.state.Status, s.state.ErrorCode = s.config.Now().UTC(), "applied", ""
	if err := s.persistLocked(); err != nil {
		s.state.Status, s.state.ErrorCode = "error", "availability_apply_failed"
		return failAt("diagnostic_storage", "diagnostic_storage_unavailable", err)
	}
	return nil
}

func (s *Server) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *Server) load() error {
	body, err := os.ReadFile(s.config.StatePath)
	if err != nil {
		return failAt("diagnostic_storage", "diagnostic_storage_unavailable", err)
	}
	if len(body) > 16<<10 {
		return ErrInvalidConfig
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var state State
	if decoder.Decode(&state) != nil || state.Schema != ProtocolV1 || !validMode(state.DesiredMode) || state.DesiredVersion < 0 || !validStatus(state.Status) {
		return ErrInvalidConfig
	}
	s.state = state
	return nil
}

func isPeerClosedError(err error) bool {
	return err == syscall.EPIPE || err == syscall.ECONNRESET || err == syscall.ENOTCONN
}

func (s *Server) persistLocked() error {
	body, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	directory := filepath.Dir(s.config.StatePath)
	// This directory is shared with the enrolled user's hostd token. Keep it
	// traversable for hostd while the policy file itself remains owner-only.
	if err := secureDirectory(directory, 0o755); err != nil {
		return err
	}
	return atomicfile.Write(s.config.StatePath, body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

func (s *Server) respond(writer io.Writer, value Response) error {
	return json.NewEncoder(writer).Encode(value)
}
func (s *Server) errorResponse(code string) Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := s.response(s.state)
	value.ErrorCode = code
	return value
}
func (s *Server) response(state State) Response {
	return Response{Schema: ProtocolV1, Status: state.Status, DesiredMode: state.DesiredMode, DesiredVersion: state.DesiredVersion, ObservedMode: state.ObservedMode, ObservedVersion: state.ObservedVersion, ObservedAt: state.ObservedAt, ErrorCode: state.ErrorCode, HostServiceVersion: s.config.Version, Scope: "system", UpdateHealth: "unknown"}
}
func validMode(mode string) bool { return mode == AllowSleep || mode == KeepAwake }
func validStatus(status string) bool {
	return status == "applied" || status == "pending" || status == "error"
}
func secureDirectory(path string, mode os.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidConfig
	}
	return os.Chmod(path, mode)
}
