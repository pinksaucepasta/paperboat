package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// validateMachineService revalidates the exact signed actor/session/target at the
// authoritative server before probing the origin and throughout the live flow.
func (s *runtimeObservationSender) validateMachineService(ctx context.Context, binding nativeprivate.Binding) error {
	if binding.ResourceKind != "machine_service" || binding.OwnerEndpointID != s.machineID || binding.InstallationGeneration != int64(s.installationGeneration) || binding.BootID != s.lazyBootID {
		return admission.ErrRevoked
	}
	if err := binding.ValidateShape(); err != nil {
		return errors.Join(admission.ErrRevoked, err)
	}
	// An unrelated service starting or stopping advances the announcement generation (for access to
	// this very machine, `pb access`'s own listener does), so the binding's generation only has to be
	// no newer than the current one; what must hold is that its exact target is still announced.
	announced := s.machineServiceAnnounced(binding)
	if !announced {
		// The service may have started after the last scan: a port reused right after its previous
		// listener stopped is still listed at the server while this host has withdrawn it. Look once
		// more before refusing (access-machine read 0 bytes from a just-started origin).
		s.machineServicesObservation(ctx)
		announced = s.machineServiceAnnounced(binding)
	}
	if !announced {
		return admission.ErrRevoked
	}
	// Outer fields identify the authenticated accessor; the expected target uses
	// the existing runtime authorization schema, without the duplicated actor IDs.
	expected := binding
	expected.UserID = ""
	expected.CLIClientSessionID = ""
	expected.AccessSessionID = ""
	body, err := json.Marshal(struct {
		EnvironmentID      string                `json:"environment_id"`
		ResourceID         string                `json:"resource_id"`
		UserID             string                `json:"user_id"`
		CLIClientSessionID string                `json:"cli_client_session_id"`
		AccessSessionID    string                `json:"access_session_id"`
		Expected           nativeprivate.Binding `json:"expected"`
	}{s.environmentID, s.machineID, binding.UserID, binding.CLIClientSessionID, binding.AccessSessionID, expected})
	if err != nil {
		return err
	}
	resp, err := s.signedPost(ctx, "/v1/runtime-machine-services/authorize", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound {
		s.mcp.forget(binding)
		return admission.ErrRevoked
	}
	if resp.StatusCode != http.StatusOK {
		return errorreport.HTTPStatusFailure(resp)
	}
	var result struct {
		Data struct {
			ExpiresAt time.Time    `json:"expires_at"`
			MCP       *mcpGateWire `json:"mcp"`
		} `json:"data"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 64<<10))
	if decoder.Decode(&result) != nil || decoder.Decode(&struct{}{}) != io.EOF || result.Data.ExpiresAt.IsZero() {
		return errors.New("machine service authority response invalid")
	}
	return s.mcp.store(binding, result.Data.MCP)
}

// signedPost sends body to path on the control plane with the machine's token and proof, bounded to 5 s.
func (s *runtimeObservationSender) signedPost(ctx context.Context, path string, body []byte) (*http.Response, error) {
	endpoint, err := url.Parse(s.endpoint)
	if err != nil {
		return nil, err
	}
	endpoint.Path, endpoint.RawQuery, endpoint.Fragment = path, "", ""
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	token, err := s.tokens.Token(callCtx)
	if err != nil {
		cancel()
		return nil, err
	}
	operation, err := s.operationID()
	if err != nil {
		cancel()
		return nil, err
	}
	proof, err := s.proofs.Proof(callCtx, operation, http.MethodPost, endpoint.Path, body)
	if err != nil {
		cancel()
		return nil, err
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Paperboat-Machine-Identity", token) // the runtime carrier endpoints (MCP audit upload) verify it too
	req.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// machineServiceAnnounced reports whether the announced set holds the loopback target address
// ("127.0.0.1:5432" or "[::1]:5432") of a binding.
func (s *runtimeObservationSender) machineServiceAnnounced(binding nativeprivate.Binding) bool {
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	return binding.AnnouncementGeneration <= int64(s.machineServicesGeneration) && machineServiceAnnounced(s.machineServicesPorts, binding.TargetAddress)
}

func machineServiceAnnounced(ports []api.MachineServicePort, address string) bool {
	host, portText, err := net.SplitHostPort(address)
	port, portErr := strconv.Atoi(portText)
	if err != nil || portErr != nil {
		return false
	}
	family := "ipv4"
	if host == "::1" {
		family = "ipv6"
	}
	for _, announced := range ports {
		if announced.Port == port && announced.AddressFamily == family {
			return true
		}
	}
	return false
}
