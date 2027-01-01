package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// validateMachineService revalidates the exact signed actor/session/target at the
// authoritative server before probing the origin and throughout the live flow.
func (s *runtimeObservationSender) validateMachineService(ctx context.Context, binding nativeprivate.Binding) error {
	if binding.ResourceKind != "machine_service" || binding.OwnerEndpointID != s.machineID || binding.InstallationGeneration != int64(s.installationGeneration) || binding.BootID != s.machineServicesBootID() {
		return admission.ErrRevoked
	}
	if err := binding.ValidateShape(); err != nil {
		return errors.Join(admission.ErrRevoked, err)
	}
	// An unrelated service starting or stopping advances the announcement generation (for access to
	// this very machine, `pb access`'s own listener does), and during an update the next worker announces while
	// this one still serves, so the binding's generation may differ either way: the server compares it with the
	// latest one below. What must hold here is that its exact target is still announced.
	announced := s.retired.Load() || s.machineServiceAnnounced(binding)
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
	_, err := s.nativePrivateGrant(ctx, binding)
	return err
}

// nativePrivateGrant is authorizeNativePrivate through the coalescing cache: concurrent flows and lease polls of one
// binding ask the server once per machineServiceGrantFreshness, and a machine event drops every remembered answer.
func (s *runtimeObservationSender) nativePrivateGrant(ctx context.Context, binding nativeprivate.Binding) (nativePrivateAuthority, error) {
	return s.machineServiceGrants.check(ctx, binding, func(ctx context.Context) (nativePrivateAuthority, error) {
		return s.authorizeNativePrivate(ctx, binding)
	})
}

// nativePrivateAuthority is the server's answer for a live private flow. Service is set for machine_lan_service:
// the published service, its kind ("host" or "subnet"), target (IP, DNS name or CIDR) and network.
type nativePrivateAuthority struct {
	ExpiresAt time.Time `json:"expires_at"`
	Service   *struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Target  string `json:"target"`
		Network string `json:"network"`
	} `json:"service,omitempty"`
	Denied []string `json:"denied,omitempty"` // targets a deny rule closes to this grant (IP, DNS name or CIDR)
}

// authorizeNativePrivate asks the server whether the binding's exact actor, session and target are still allowed
// (published, policy, fences); 401/403/404 revoke the flow.
func (s *runtimeObservationSender) authorizeNativePrivate(ctx context.Context, binding nativeprivate.Binding) (nativePrivateAuthority, error) {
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
		return nativePrivateAuthority{}, err
	}
	endpoint, err := url.Parse(s.endpoint)
	if err != nil {
		return nativePrivateAuthority{}, err
	}
	endpoint.Path = "/v1/runtime-machine-services/authorize"
	endpoint.RawQuery = ""
	endpoint.Fragment = ""
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	token, err := s.tokens.Token(callCtx)
	if err != nil {
		return nativePrivateAuthority{}, refusal(err)
	}
	operation, err := s.operationID()
	if err != nil {
		return nativePrivateAuthority{}, err
	}
	proof, err := s.proofs.Proof(callCtx, operation, http.MethodPost, endpoint.Path, body)
	if err != nil {
		return nativePrivateAuthority{}, err
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nativePrivateAuthority{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nativePrivateAuthority{}, refusal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound {
		return nativePrivateAuthority{}, admission.ErrRevoked
	}
	if resp.StatusCode != http.StatusOK {
		return nativePrivateAuthority{}, errorreport.HTTPStatusFailure(resp)
	}
	var result struct {
		Data nativePrivateAuthority `json:"data"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 1<<18))
	if decoder.Decode(&result) != nil || decoder.Decode(&struct{}{}) != io.EOF || result.Data.ExpiresAt.IsZero() {
		return nativePrivateAuthority{}, errMachineServiceAuthorityInvalid
	}
	return result.Data, nil
}

// refusal is ErrRevoked for a request held back because the server just refused this machine's sign-in: that is its answer, not
// an outage.
func refusal(err error) error {
	if errors.Is(err, api.ErrUnauthenticated) {
		return errors.Join(admission.ErrRevoked, err)
	}
	return err
}

// machineServiceAnnounced reports whether the announced set holds the loopback target address
// ("127.0.0.1:5432" or "[::1]:5432") of a binding.
func (s *runtimeObservationSender) machineServiceAnnounced(binding nativeprivate.Binding) bool {
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	ports := s.machineServicesPorts
	if binding.Protocol == wire.UDP {
		ports = s.machineServicesUDPPorts
	}
	return machineServiceAnnounced(ports, binding.TargetAddress)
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
