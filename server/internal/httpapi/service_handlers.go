package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

func serviceError(w http.ResponseWriter, r *http.Request, e error) {
	var taken *machineservices.NameTakenError
	var held *machineservices.TargetTakenError
	switch {
	case expectedHTTPErrorOnly(e, machineservices.ErrCheckQueueFull):
		writeError(w, r, 409, "check_queue_full", fmt.Sprintf("This machine already has %d devices waiting for a port check. Open this one again in a moment.", machineservices.MaxWaitingChecks))
	case errors.As(e, &held):
		writeError(w, r, 409, "target_taken", fmt.Sprintf("%s is already published at %s. Change or unpublish that service first.", held.Name, held.Target))
	case errors.As(e, &taken):
		code := "name_taken"
		if errors.Is(e, machineservices.ErrNameIsMachine) {
			code = "name_is_machine"
		}
		writeError(w, r, 409, code, taken.Error())
	case expectedHTTPErrorOnly(e, machineservices.ErrServiceNotFound):
		writeError(w, r, 404, "not_found", "No such service in this workspace.")
	case expectedHTTPErrorOnly(e, wire.ErrTargetRefused):
		writeError(w, r, 422, "target_refused", "That target is never a service: loopback, link-local, cloud metadata, unspecified, multicast and broadcast addresses, and .local, .lan, localhost and single-label names are refused. Use the host's LAN address or full DNS name.")
	case expectedHTTPErrorOnly(e, wire.ErrInvalid):
		writeError(w, r, 400, "invalid", "A name is one lowercase DNS label that is not a number (letters, digits and '-', at most 63). kind is port (with port 1-65535), host (target: an IP address or DNS name) or subnet (target: a CIDR, IPv4 /16-/32 or IPv6 /48-/128), or host_port (on: the published host or subnet service of the machine it stands on, port, and in a subnet the target); a host or host_port is machine or top_level scope and a subnet machine scope. ports is a list of ports and ranges like [22, 80, \"8000-8100\", \"53/udp\"] (at most 128 ranges and 1024 ports); there is no \"all\".")
	case errors.Is(e, teams.ErrSSORequired):
		writeWorkspaceError(w, r, workspace.ErrSSORequired)
	case errors.Is(e, workspace.ErrForbidden):
		writeWorkspaceError(w, r, workspace.ErrForbidden)
	case expectedHTTPErrorOnly(e, machineservices.ErrPublishDenied):
		writeError(w, r, 403, "publish_denied", "A workspace policy rule (action publish_service) denies publishing services on this machine. Ask a workspace owner or admin.")
	case expectedHTTPErrorOnly(e, machineservices.ErrDenied):
		writeError(w, r, 403, "forbidden", "Machine services need machine management (the policy action machine_manage only renames and unpublishes the machine's own ports); all-machines and top-level names need a workspace owner or admin, and a top-level host also management of its machine.")
	case expectedHTTPErrorOnly(e, machineservices.ErrServiceLimit):
		writeError(w, r, 409, "limit_reached", fmt.Sprintf("This workspace has %d services, the most it can have. Unpublish one first.", machineservices.MaxWorkspaceServices()))
	case expectedHTTPErrorOnly(e, machineservices.ErrNotInSubnet):
		writeError(w, r, 422, "not_in_subnet", "That address is not in this published subnet. Use an address inside its range, or publish the host as its own service.")
	case expectedHTTPErrorOnly(e, machineservices.ErrNoMAC):
		writeError(w, r, 409, "no_mac", "Only a host service can be woken, once its machine has seen it on. Turn the device on once, then wake it.")
	case expectedHTTPErrorOnly(e, machineservices.ErrDiscoveryBusy):
		w.Header().Set("Retry-After", strconv.Itoa(int(machineservices.DiscoveryInterval.Seconds())))
		writeError(w, r, 429, "rate_limited", "This machine was scanned less than 30 seconds ago. Wait a moment and scan again.")
	case expectedHTTPErrorOnly(e, machineservices.ErrMachineOffline):
		writeError(w, r, 409, "machine_offline", "The machine is offline. Start it, then try again.")
	case expectedHTTPErrorOnly(e, machineservices.ErrElsewhere):
		writeError(w, r, 409, "other_network", "The machine is not in this service's network now. It works again once the machine is back there.")
	case expectedHTTPErrorOnly(e, machineservices.ErrDenyAdmin):
		writeError(w, r, 403, "forbidden", "An access rule blocks this service, so only an owner or admin of the workspace with that rule can change its address.")
	case expectedHTTPErrorOnly(e, machineservices.ErrNotRequested):
		writeError(w, r, 409, "not_requested", "This result answers no pending request.")
	default:
		machineServiceError(w, r, e)
	}
}

// serviceWorkspace is the selected workspace, personal when none is selected.
func serviceWorkspace(r *http.Request) workspace.Scope {
	if scope, ok := workspace.FromContext(r.Context()); ok {
		return scope
	}
	return workspace.Scope{ID: "personal"}
}

// decodeServiceBody reads one JSON value of at most 4 KiB. Unknown fields are ignored like every receiver's.
func decodeServiceBody(r *http.Request, into any) bool {
	d := json.NewDecoder(io.LimitReader(r.Body, 4097))
	return d.Decode(into) == nil && d.Decode(&struct{}{}) == io.EOF
}

func servicePrincipal(w http.ResponseWriter, r *http.Request) (string, bool) {
	noStore(w)
	p, ok := principalFromContext(r.Context())
	if !ok {
		writeError(w, r, 401, "unauthenticated", "Authentication is required.")
		return "", false
	}
	return p.User.ID, true
}

// services serves GET (a page of the selected workspace's services; machine_id, kind, q, limit, offset or cursor) and
// POST (publish) /v1/services.
func services(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		scope := serviceWorkspace(r)
		if r.Method == http.MethodPost {
			var in wire.ServicePublish
			if !decodeServiceBody(r, &in) {
				serviceError(w, r, wire.ErrInvalid)
				return
			}
			r = withSSONamed(r, actor, usermachines.SSOSubject{Machine: in.MachineID})
			out, e := s.PublishService(r.Context(), actor, scope, in)
			if e != nil {
				serviceError(w, r, e)
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: out})
			return
		}
		query, after, ok := readKeysetInventoryQuery(w, r, cursorList(r, "services", actor), nil, "machine_id", "kind")
		if !ok {
			return
		}
		machine, ok := readMachineIDFilter(w, r)
		if !ok {
			return
		}
		kind := r.URL.Query().Get("kind")
		if kind != "" && kind != wire.KindPort && kind != wire.KindHost && kind != wire.KindSubnet && kind != wire.KindHostPort {
			writeError(w, r, 400, "invalid_inventory_query", "Use one valid limit (1–200), an offset or a cursor, and supported inventory filters.")
			return
		}
		q := machineservices.ServiceQuery{MachineID: machine, Kind: kind, Q: query.Q, Limit: query.Limit, Offset: query.Offset}
		if after != nil {
			q.AfterKey, q.After = after[0], after[1]
		}
		page, e := s.ListServices(r.Context(), actor, scope, q)
		if e != nil {
			serviceError(w, r, e)
			return
		}
		data := paging.ByOffset(page.Items, query.Limit, query.Offset, page.Total)
		if page.More {
			data.NextCursor = cursorList(r, "services", actor).Cursor(page.NextKey, page.NextID)
		}
		writeJSON(w, 200, SuccessResponse{Data: data})
	}
}

// serviceItem serves PATCH (rename, add or remove ports) and DELETE (unpublish) /v1/services/{service_id}.
func serviceItem(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		scope, id := serviceWorkspace(r), r.PathValue("service_id")
		if r.Method == http.MethodDelete {
			if e := s.UnpublishService(r.Context(), actor, scope, id); e != nil {
				serviceError(w, r, e)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var in wire.ServiceChange
		if !decodeServiceBody(r, &in) {
			serviceError(w, r, wire.ErrInvalid)
			return
		}
		out, e := s.ChangeService(r.Context(), actor, scope, id, in)
		if e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: out})
	}
}

// serviceHosts serves GET (a page: q, limit, offset) and POST ({ip}: give one host an address)
// /v1/services/{service_id}/hosts of a subnet service.
func serviceHosts(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		scope, id := serviceWorkspace(r), r.PathValue("service_id")
		if r.Method == http.MethodPost {
			var in wire.SubnetHostAdd
			if !decodeServiceBody(r, &in) {
				serviceError(w, r, wire.ErrInvalid)
				return
			}
			out, e := s.AddSubnetHost(r.Context(), actor, scope, id, in.IP)
			if expectedHTTPErrorOnly(e, machineservices.ErrDenied) {
				writeError(w, r, 403, "forbidden", "No access rule lets you reach this host. If it is published as its own service, the rule must name that service. Ask a workspace owner or admin.")
				return
			}
			if e != nil {
				serviceError(w, r, e)
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: out})
			return
		}
		query, ok := readInventoryQuery(w, r, nil, false)
		if !ok {
			return
		}
		page, e := s.SubnetHosts(r.Context(), actor, scope, id, query.Q, query.Limit, query.Offset)
		if e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: paging.ByOffset(page.Items, query.Limit, query.Offset, page.Total)})
	}
}

// serviceWake serves POST /v1/services/{service_id}/wake: the publishing machine sends a Wake-on-LAN packet.
func serviceWake(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		if e := s.WakeService(r.Context(), actor, serviceWorkspace(r), r.PathValue("service_id")); e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, http.StatusAccepted, SuccessResponse{Data: map[string]string{"state": wire.DiscoveryPending}})
	}
}

// servicePortCheck serves POST /v1/services/{service_id}/check {ip?}: somebody opened the device, so the publishing
// machine checks all its ports next, one device at a time (not again within a minute; a bounded number wait).
func servicePortCheck(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		var in wire.PortCheck
		if !decodeServiceBody(r, &in) {
			serviceError(w, r, wire.ErrInvalid)
			return
		}
		if e := s.RequestPortCheck(r.Context(), actor, serviceWorkspace(r), r.PathValue("service_id"), in.IP); e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, http.StatusAccepted, SuccessResponse{Data: map[string]string{"state": wire.DiscoveryPending}})
	}
}

// machineDiscover serves POST /v1/machines/{machine_id}/discover {warm}: the machine lists its LAN neighbours.
func machineDiscover(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		var in struct {
			Warm bool `json:"warm"`
		}
		if !decodeServiceBody(r, &in) {
			serviceError(w, r, wire.ErrInvalid)
			return
		}
		if e := s.RequestDiscovery(r.Context(), actor, r.PathValue("machine_id"), in.Warm); e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, http.StatusAccepted, SuccessResponse{Data: map[string]string{"state": wire.DiscoveryPending}})
	}
}

// machineDiscovered serves GET /v1/machines/{machine_id}/discovered.
func machineDiscovered(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		out, e := s.Discovered(r.Context(), actor, serviceWorkspace(r), r.PathValue("machine_id"))
		if e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: out})
	}
}

// machineExitNode serves GET and PUT /v1/machines/{machine_id}/exit-node (machine managers) for the selected workspace; with
// none selected, for the one the machine lives in.
func machineExitNode(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		machine := r.PathValue("machine_id")
		scope, _ := workspace.FromContext(r.Context())
		if r.Method == http.MethodPut {
			var in wire.ExitNode
			if !decodeServiceBody(r, &in) {
				serviceError(w, r, wire.ErrInvalid)
				return
			}
			if e := s.SetExitNode(r.Context(), actor, scope, machine, in.Offered); e != nil {
				serviceError(w, r, e)
				return
			}
		}
		offered, e := s.ExitNodeOffered(r.Context(), actor, scope, machine)
		if e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: wire.ExitNode{Offered: offered}})
	}
}

// verifyRuntimeMachine reads a body of at most limit bytes and the machine's signed runtime identity over it (as
// /v1/runtime-machine-services/authorize does). The machine is chosen only by the verified proof.
func verifyRuntimeMachine(w http.ResponseWriter, r *http.Request, identities machineRequestVerifier, limit int) (string, []byte, bool) {
	identity, body, ok := verifyRuntimeClaims(w, r, identities, limit)
	return identity.MachineID, body, ok
}

func verifyRuntimeClaims(w http.ResponseWriter, r *http.Request, identities machineRequestVerifier, limit int) (controlplane.MachineRequestClaims, []byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	proof, perr := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
	if err != nil || len(body) > limit || perr != nil || len(proof) == 0 || identities == nil {
		writeError(w, r, 401, "unauthenticated", "Current signed runtime identity is required.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	identity, err := identities.VerifyMachineRequest(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), proof, r.Method, r.URL.Path, body)
	if err != nil {
		writeMachineProofFailure(w, r, err, "unauthenticated", "Current signed runtime identity is required.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	if identity.MachineID == "" {
		writeError(w, r, 401, "unauthenticated", "Current signed runtime identity is required.")
		return controlplane.MachineRequestClaims{}, nil, false
	}
	return identity, body, true
}

// runtimeLANRequests serves GET /v1/runtime-lan-requests to the machine itself: its pending discovery, common-port
// checks and wake requests.
func runtimeLANRequests(identities machineRequestVerifier, s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		machine, _, ok := verifyRuntimeMachine(w, r, identities, 0)
		if !ok {
			return
		}
		out, e := s.LANRequests(r.Context(), machine)
		if e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: out})
	}
}

// runtimeDiscoveries serves POST /v1/runtime-discoveries from the machine itself: a discovery's neighbours (or why
// it failed), with probe set a host service's common-port check result, with learned set a host service's MAC,
// with woke set what became of a wake request, or with seen set what its own scan sees (answered: what moved).
func runtimeDiscoveries(identities machineRequestVerifier, s *machineservices.Service, limiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		machine, body, ok := verifyRuntimeMachine(w, r, identities, wire.MaxDiscoveryBody)
		if !ok || machineLimited(w, r, limiter, machine, "This machine reports too often. Retry after the delay.") {
			return
		}
		var in wire.DiscoveryReport
		d := json.NewDecoder(bytes.NewReader(body))
		if d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF {
			serviceError(w, r, wire.ErrInvalid)
			return
		}
		in, e := wire.ValidateDiscoveryReport(in)
		if e == nil && in.Seen != nil {
			out, e := s.RecordSighting(r.Context(), machine, *in.Seen)
			if e != nil {
				serviceError(w, r, e)
				return
			}
			writeJSON(w, 200, SuccessResponse{Data: out})
			return
		}
		if e == nil && in.Probe != nil {
			e = s.RecordProbe(r.Context(), machine, *in.Probe)
		} else if e == nil && in.Learned != nil {
			e = s.RecordMAC(r.Context(), machine, *in.Learned)
		} else if e == nil && len(in.Networks) > 0 {
			e = s.RecordNetworks(r.Context(), machine, in.Networks)
		} else if e == nil && in.Used != nil {
			e = s.RecordUsed(r.Context(), machine, *in.Used)
		} else if e == nil && in.Woke != nil {
			e = s.RecordWake(r.Context(), machine, *in.Woke)
		} else if e == nil {
			e = s.RecordDiscovery(r.Context(), machine, in)
		}
		if e != nil {
			serviceError(w, r, e)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// machineFrontDesk serves GET and PUT /v1/machines/{machine_id}/front-desk.
func machineFrontDesk(s *machineservices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := servicePrincipal(w, r)
		if !ok {
			return
		}
		machine := r.PathValue("machine_id")
		if r.Method == http.MethodPut {
			var in wire.FrontDesk
			if !decodeServiceBody(r, &in) || !wire.ValidFrontDesk(in) {
				writeError(w, r, 400, "invalid", "A front desk is a port (1-65535) and a scheme, http or https.")
				return
			}
			if e := s.SetFrontDesk(r.Context(), actor, serviceWorkspace(r), machine, in); e != nil {
				serviceError(w, r, e)
				return
			}
		}
		desk, e := s.GetFrontDesk(r.Context(), actor, serviceWorkspace(r), machine)
		if e != nil {
			serviceError(w, r, e)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: desk})
	}
}
