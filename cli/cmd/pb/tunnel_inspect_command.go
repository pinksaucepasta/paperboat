package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

var errInspectorDaemonUnavailable = errors.New("remote inspector unavailable: check the owner daemon and your native connection")

// errInspectorGrantDenied reports a denied grant without exposing token material.
var errInspectorGrantDenied = errors.New("inspector access denied for this account and action: request an explicit inspect or replay grant for the exact resource")

type inspectorCaller interface {
	do(context.Context, string, string, string, any, url.Values) ([]byte, int, error)
}

// inspectorNativeClient sends inspector calls to the local daemon, which owns the one native
// peer session of this identity; the CLI process never opens a second one.
type inspectorNativeClient struct {
	daemon interface {
		InspectorRequest(context.Context, localapi.InspectorRequest) (localapi.InspectorResult, error)
	}
	access api.InspectorAccess
}

func (c *inspectorNativeClient) do(ctx context.Context, grant, method, path string, body any, query url.Values) ([]byte, int, error) {
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
	}
	result, err := c.daemon.InspectorRequest(ctx, localapi.InspectorRequest{Access: c.access, Grant: grant, Method: method, Path: path, Query: query.Encode(), Body: payload})
	if err != nil {
		return nil, 0, err
	}
	return result.Payload, result.Status, nil
}

// inspectorDaemonError preserves the daemon's stable error code so callers
// branch on Code instead of parsing message text.
type inspectorDaemonError struct {
	Status int
	Code   string
	Reason string
}

func (e *inspectorDaemonError) Error() string {
	if e == nil {
		return "inspector request failed"
	}
	switch e.Code {
	case "inspector_authority_stale":
		return "inspector authority changed; list captures again and retry"
	case "inspector_generation_stale":
		return "resource changed since capture; list captures again and retry"
	case "inspector_not_found", "inspector_expired", "inspector_not_enabled":
		return "capture is unavailable (expired, purged, disabled or never captured)"
	case "inspector_replay_ineligible":
		switch e.Reason {
		case "edit_path":
			return "the edited path must be a path of the same service, starting with /"
		case "edit_path_outside":
			return "the edited path is outside this route's path"
		case "edit_header":
			return "an edited header is invalid or one Paperboat sets itself (Host, X-Forwarded-*, Content-Length)"
		case "":
		default:
			return "capture cannot be replayed: " + e.Reason
		}
		return "capture cannot be replayed"
	case "inspector_replay_conflict":
		return "idempotency key was already used for a different replay; use a fresh key"
	case "inspector_replay_ambiguous":
		return "replay result is ambiguous: the origin may have received the request; do not retry with a new key, reuse the same idempotency key to recover the outcome"
	case "inspector_busy":
		return "daemon is busy with other replays; retry shortly"
	case "inspector_audit_unavailable", "inspector_over_budget":
		return "daemon cannot record the replay right now; retry shortly"
	case "inspector_forbidden", "inspector_unauthorized":
		return errInspectorGrantDenied.Error()
	default:
		return "inspector request failed: " + e.Code
	}
}

func decodeInspectorDaemonError(status int, payload []byte) error {
	var envelope struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	if decoder.Decode(&envelope) != nil || strings.TrimSpace(envelope.Code) == "" {
		return errInspectorDaemonUnavailable
	}
	return commandRejection{reason: commandRejectInspector, cause: &inspectorDaemonError{Status: status, Code: envelope.Code, Reason: envelope.Reason}}
}

// inspectorNotEnabled reports whether the daemon said capture was never enabled for the resource.
func inspectorNotEnabled(err error) bool {
	var daemonErr *inspectorDaemonError
	return errors.As(err, &daemonErr) && daemonErr.Code == "inspector_not_enabled"
}

type inspectorCapture struct {
	ID                string              `json:"id"`
	ResourceID        string              `json:"resource_id"`
	ResourceGen       uint64              `json:"resource_generation"`
	RouteGen          uint64              `json:"route_generation"`
	TargetGen         uint64              `json:"target_generation"`
	Method            string              `json:"method"`
	URL               string              `json:"url"`
	URLTruncated      bool                `json:"url_truncated"`
	RequestHeaders    map[string][]string `json:"request_headers"`
	ResponseHeaders   map[string][]string `json:"response_headers"`
	HeadersTruncated  bool                `json:"headers_truncated"`
	RequestBody       string              `json:"request_body"`
	RequestBodyEnc    string              `json:"request_body_encoding"`
	RequestBodyState  string              `json:"request_body_state"`
	ResponseBody      string              `json:"response_body"`
	ResponseBodyEnc   string              `json:"response_body_encoding"`
	ResponseBodyState string              `json:"response_body_state"`
	ResponseStatus    int                 `json:"response_status"`
	ErrorCode         string              `json:"error_code"`
	State             string              `json:"state"`
	ReplayIneligible  string              `json:"replay_ineligible"`
	ReplayOf          string              `json:"replay_of"`
	RequestBytes      int64               `json:"request_bytes"`
	ResponseBytes     int64               `json:"response_bytes"`
	StartedAt         time.Time           `json:"started_at"`
	RespondedAt       *time.Time          `json:"responded_at,omitempty"`
	FinishedAt        time.Time           `json:"finished_at"`
	Cut               bool                `json:"cut,omitempty"`
}

func inspectorReplayMarker(original string) string {
	if original == "" {
		return ""
	}
	return " (replay of " + original + ")"
}

type inspectorReplayResult struct {
	IdempotencyKey    string    `json:"idempotency_key,omitempty"`
	OperationID       string    `json:"operation_id"`
	CaptureID         string    `json:"capture_id"`
	ResourceID        string    `json:"resource_id"`
	Method            string    `json:"method"`
	URL               string    `json:"url"`
	RequestBodyState  string    `json:"request_body_state"`
	ResponseStatus    int       `json:"response_status"`
	ResponseBodyState string    `json:"response_body_state"`
	ReplayRecordID    string    `json:"replay_record_id"`
	SideEffects       string    `json:"side_effects"`
	StartedAt         time.Time `json:"started_at"`
	FinishedAt        time.Time `json:"finished_at"`
	ErrorCode         string    `json:"error_code"`
	Code              string    `json:"code"`
}

func decodeInspectorPayload(payload []byte, out any) error {
	// Tolerant decode: the daemon envelope carries schema/kind/resource
	// fields around the shapes below, and must stay forward-compatible.
	decoder := json.NewDecoder(bytes.NewReader(payload))
	if err := decoder.Decode(out); err != nil {
		return errInspectorDaemonUnavailable
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errInspectorDaemonUnavailable
	}
	return nil
}

func validInspectorResourceID(value string) bool {
	return len(value) >= 1 && len(value) <= 256 && value == strings.TrimSpace(value) && !strings.ContainsAny(value, "\x00\r\n\t /\\?#%")
}

type inspectorClients struct {
	server  *api.Client
	daemon  inspectorCaller
	prepare func(context.Context, api.InspectorCredential, inspectorTarget, string) error
	close   func() error
	ctx     context.Context
}

func productionInspectorClients(command *cobra.Command) (*inspectorClients, error) {
	inThisMachinesTeam(command)
	d, err := buildDeps(actionContext(command, nil))
	if err != nil {
		return nil, err
	}
	if d.peerLocal == nil {
		return nil, errInspectorDaemonUnavailable
	}
	_, err = d.auth.Credential()
	if err != nil {
		return nil, err
	}
	server, err := newWorkspaceAPIClient(actionContext(command, nil), d.cfg.ServerURL, d.auth)
	if err != nil {
		return nil, err
	}
	remote := &inspectorNativeClient{daemon: d.peerLocal}
	return &inspectorClients{server: server, daemon: remote, ctx: command.Context(),
		prepare: func(ctx context.Context, grant api.InspectorCredential, target inspectorTarget, action string) error {
			access, err := server.ResolveInspectorAccess(ctx, grant.Token, tunnelv1.Kind, target.resource, target.route, action, "native")
			if err == nil {
				remote.access = access
			}
			return err
		}}, nil
}

// inspectorTarget is one exact credential scope: the tunnel and route IDs as the server binds them.
type inspectorTarget struct {
	resource, route string
}

func resolveTunnelInspectorTarget(ctx context.Context, client *api.Client, tunnelSelector, routeFlag, action string) (inspectorTarget, error) {
	if strings.HasPrefix(tunnelSelector, "tun_") && validInspectorResourceID(tunnelSelector) && routeFlag != "" {
		if !validInspectorResourceID(routeFlag) {
			return inspectorTarget{}, errors.New("route argument is invalid")
		}
		return inspectorTarget{resource: tunnelSelector, route: routeFlag}, nil
	}
	targets, err := client.ResolveInspectorTargets(ctx, tunnelSelector, action)
	if err != nil {
		return inspectorTarget{}, err
	}
	resources := map[string]bool{}
	selected := []api.InspectorTarget{}
	for _, target := range targets {
		resources[target.ResourceID] = true
		if routeFlag == "" || target.RouteID == routeFlag {
			selected = append(selected, target)
		}
	}
	if len(resources) > 1 {
		return inspectorTarget{}, errors.New("tunnel name is ambiguous; use a canonical tunnel ID")
	}
	if len(selected) == 0 {
		return inspectorTarget{}, errors.New("tunnel has no matching route authorized for this inspector action")
	}
	if len(selected) > 1 {
		ids := make([]string, 0, len(selected))
		for _, target := range selected {
			ids = append(ids, target.RouteID)
		}
		return inspectorTarget{}, fmt.Errorf("tunnel has %d routes; retry with --route set to one of: %s", len(selected), strings.Join(ids, ", "))
	}
	return inspectorTarget{resource: selected[0].ResourceID, route: selected[0].RouteID}, nil
}

// withInspectorGrant issues the caller's own grant for one action, runs the
// daemon operation, and retries exactly once with a fresh issuance when the
// daemon reports a denial (covering generation advances between issuance and
// use). A second denial surfaces; transport failures never trigger issuance.
func withInspectorGrant(clients *inspectorClients, target inspectorTarget, action string, run func(ctx context.Context, grant string) (bool, error)) error {
	if clients == nil {
		return errInspectorGrantDenied
	}
	for attempt := 0; attempt < 2; attempt++ {
		grant, err := tunnelDependenciesOf(clients.ctx).issueInspector(clients.ctx, clients.server, tunnelv1.Kind, target.resource, target.route, action)
		if err != nil {
			return err
		}
		retry, runErr := func() (bool, error) {
			defer func() {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(clients.ctx), 5*time.Second)
				defer cancel()
				_ = clients.server.RevokeInspectorCredential(cleanupCtx, grant.CredentialID)
			}()
			if clients.prepare != nil {
				if err := clients.prepare(clients.ctx, grant, target, action); err != nil {
					return false, err
				}
			}
			return run(clients.ctx, grant.Token)
		}()
		if runErr == nil || !retry || attempt == 1 {
			return runErr
		}
	}
	return errInspectorGrantDenied
}

// daemonDenied reports whether a daemon call failed with a denial worth one
// fresh-issuance retry (as opposed to a terminal or transport failure).
func daemonDenied(status int, payload []byte) bool {
	return status == http.StatusForbidden
}

func tunnelInspectCommand() *cobra.Command {
	command := tunnelCommand("inspect <tunnel>", "Show daemon-local HTTP captures", cobra.ExactArgs(1), runTunnelInspect)
	command.Flags().String("route", "", "inspect one route ID (required when the tunnel has several routes)")
	command.Flags().String("cursor", "", "continue after a capture cursor")
	command.Flags().Int("limit", 20, "maximum captures per request (1-100)")
	command.Flags().String("min-size", "", "only captures whose response body is at least this big, for example 100KB or 2MB")
	command.Flags().String("min-request-size", "", "only captures whose request body is at least this big")
	command.Flags().String("filter", "", `only matching captures: text, status:5xx, method:post, path:/hooks, header:name=value, after:15m, before:10:30`)
	command.Flags().String("har", "", "write the matching captures, or the one named by --id, to this HAR file")
	command.Flags().Bool("har-secrets", false, "leave sign-in, cookie and signature headers and secrets in addresses in the --har file")
	command.Flags().String("id", "", "show one capture by ID, with its headers and bodies")
	command.Flags().Bool("curl", false, "print the capture named by --id as a curl command")
	command.Flags().String("shell", "", "write the --curl command for bash (also zsh), powershell or cmd (default: this system's)")
	command.Flags().Bool("enable", false, "enable capture for this resource")
	command.Flags().Bool("disable", false, "disable capture for this resource")
	command.Flags().Bool("body", false, "capture request/response bodies, and exact requests for replay, with --enable")
	command.Flags().Bool("raw", false, "keep exact requests for replay, without showing bodies, with --enable")
	command.Flags().Bool("purge", false, "purge retained captures for this resource")
	tunnelJSONFlag(command)
	return command
}

type tunnelInspectOptions struct {
	cursor    string
	limit     int
	captureID string
	enable    bool
	disable   bool
	withBody  bool
	withRaw   bool
	purge     bool
	curl      bool
	shell     string
	minSize   int64
	minBody   int64
	filter    string
	har       string
	secrets   bool
}

func readTunnelInspectOptions(command *cobra.Command) (tunnelInspectOptions, error) {
	options := tunnelInspectOptions{}
	var err error
	if options.cursor, _ = command.Flags().GetString("cursor"); len(options.cursor) > 256 || strings.ContainsAny(options.cursor, "\x00\r\n") {
		return options, errors.New("cursor is invalid")
	}
	if options.limit, _ = command.Flags().GetInt("limit"); options.limit < 1 || options.limit > 100 {
		return options, errors.New("limit must be between 1 and 100")
	}
	if options.captureID, _ = command.Flags().GetString("id"); len(options.captureID) > 256 || strings.ContainsAny(options.captureID, "\x00\r\n/") {
		return options, errors.New("id is invalid")
	}
	for name, size := range map[string]*int64{"min-size": &options.minSize, "min-request-size": &options.minBody} {
		if value, _ := command.Flags().GetString(name); value != "" {
			if *size, err = parseByteSize(value); err != nil {
				return options, usageError{err: err, publicMessage: "--" + name + " takes a size such as 500, 100KB or 2MB"}
			}
		}
	}
	options.enable, _ = command.Flags().GetBool("enable")
	options.disable, _ = command.Flags().GetBool("disable")
	options.withBody, _ = command.Flags().GetBool("body")
	options.withRaw, _ = command.Flags().GetBool("raw")
	options.purge, _ = command.Flags().GetBool("purge")
	if options.curl, _ = command.Flags().GetBool("curl"); options.curl && options.captureID == "" {
		return options, usageError{err: errors.New("--curl requires --id"), publicMessage: "--curl prints one capture: name it with --id"}
	}
	if options.shell, _ = command.Flags().GetString("shell"); options.shell == "" {
		options.shell = localCurlShell()
	} else if !options.curl || !slices.Contains(curlShells, options.shell) {
		return options, usageError{err: errors.New("invalid --shell"), publicMessage: "--shell goes with --curl and is bash, powershell or cmd"}
	}
	if (options.withBody || options.withRaw) && !options.enable {
		return options, usageError{err: errors.New("--body and --raw require --enable"),
			publicMessage: "--body and --raw only work together with --enable, for example `pb tunnel inspect <tunnel> --enable --body`"}
	}
	options.filter, _ = command.Flags().GetString("filter")
	if _, wrong := captureFilter(options.filter, time.Now()); len(wrong) > 0 {
		return options, usageError{err: errors.New("invalid --filter"), publicMessage: "--filter can't read " + wrong[0] + "; use status:5xx, method:post, path:/hooks, header:name=value, after:15m or before:10:30"}
	}
	options.har, _ = command.Flags().GetString("har")
	options.secrets, _ = command.Flags().GetBool("har-secrets")
	if options.secrets && options.har == "" {
		return options, usageError{err: errors.New("--har-secrets requires --har"), publicMessage: "--har-secrets goes with --har"}
	}
	if options.har != "" && (options.curl || options.purge || options.enable || options.disable) {
		return options, usageError{err: errors.New("--har reads captures"), publicMessage: "--har goes with a list or with --id"}
	}
	selected := 0
	for _, active := range []bool{options.purge, options.enable, options.disable, options.captureID != ""} {
		if active {
			selected++
		}
	}
	if selected > 1 {
		return options, errors.New("--purge, --enable/--disable and --id are mutually exclusive")
	}
	return options, err
}

func runTunnelInspect(command *cobra.Command, args []string) error {
	if !validInspectorResourceID(args[0]) {
		return errors.New("tunnel argument is invalid")
	}
	options, err := readTunnelInspectOptions(command)
	if err != nil {
		return err
	}
	clients, err := tunnelDependenciesOf(command.Context()).inspector(command)
	if err != nil {
		return err
	}
	if clients.close != nil {
		defer clients.close()
	}
	routeFlag, _ := command.Flags().GetString("route")
	action := "inspect"
	if options.enable || options.disable || options.purge {
		action = "replay"
	}
	target, err := resolveTunnelInspectorTarget(clients.ctx, clients.server, args[0], routeFlag, action)
	if err != nil {
		return err
	}
	return runInspectorView(command, clients, target, options, args[0])
}

func runInspectorView(command *cobra.Command, clients *inspectorClients, target inspectorTarget, options tunnelInspectOptions, display string) error {
	action := "inspect"
	if options.enable || options.disable || options.purge {
		action = "replay"
	}
	return withInspectorGrant(clients, target, action, func(ctx context.Context, grant string) (bool, error) {
		switch {
		case options.purge:
			payload, status, err := clients.daemon.do(ctx, grant, http.MethodDelete, "/v1/inspector/records", nil, url.Values{"kind": {tunnelv1.Kind}, "resource": {target.resource}, "route": {target.route}})
			if err != nil {
				return false, err
			}
			if status != http.StatusOK {
				return daemonDenied(status, payload), decodeInspectorDaemonError(status, payload)
			}
			return false, tunnelOutput(command, map[string]string{"resource_id": display, "purged": "true"}, "Purged inspector captures for "+display)
		case options.enable || options.disable:
			payload, status, err := clients.daemon.do(ctx, grant, http.MethodPut, "/v1/inspector/policy", inspectorPolicy(target.resource, target.route, options), nil)
			if err != nil {
				return false, err
			}
			if status != http.StatusOK {
				return daemonDenied(status, payload), decodeInspectorDaemonError(status, payload)
			}
			state := "disabled"
			if options.enable {
				state = "enabled"
			}
			return false, tunnelOutput(command, map[string]string{"resource_id": display, "capture": state}, "Inspector capture "+state+" for "+display)
		case options.captureID != "":
			payload, status, err := clients.daemon.do(ctx, grant, http.MethodGet, "/v1/inspector/records/"+options.captureID, nil, url.Values{"kind": {tunnelv1.Kind}, "resource": {target.resource}, "route": {target.route}})
			if err != nil {
				return false, err
			}
			if status != http.StatusOK {
				return daemonDenied(status, payload), decodeInspectorDaemonError(status, payload)
			}
			var record inspectorCapture
			if err := decodeInspectorPayload(payload, &record); err != nil {
				return false, err
			}
			if options.har != "" {
				return false, exportCaptures(command, options, []inspectorCapture{record})
			}
			if options.curl {
				line, err := captureCurl(record, options.shell)
				if err != nil {
					return false, err
				}
				return false, tunnelOutput(command, map[string]string{"curl": line}, line)
			}
			return false, tunnelOutput(command, record, captureText(record))
		default:
			page, denied, err := readCaptures(ctx, clients.daemon, grant, target, options, command.Flags().Changed("limit"))
			if err != nil {
				return denied, err
			}
			if options.har != "" {
				return false, exportCaptures(command, options, page.Records)
			}
			if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
				return false, json.NewEncoder(command.OutOrStdout()).Encode(page)
			}
			writer := command.OutOrStdout()
			if len(page.Records) == 0 && (options.minSize > 0 || options.minBody > 0 || options.filter != "") {
				_, err := fmt.Fprintln(writer, "No matching captures for "+display+".")
				return false, err
			}
			if len(page.Records) == 0 {
				_, err := fmt.Fprintln(writer, "No captures retained for "+display+". Enable capture first.")
				return false, err
			}
			for _, record := range page.Records {
				if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%s\t%s\t%s%s\n", record.ID, record.Method, record.State, record.ResponseStatus, printable(record.URL), localStart(record), formatTransferBytes(record.ResponseBytes), replayMark(record)); err != nil {
					return false, err
				}
			}
			if page.NextCursor != "" {
				_, err := fmt.Fprintf(writer, "Next cursor: %s\n", page.NextCursor)
				return false, err
			}
			return false, nil
		}
	})
}

type inspectorPage struct {
	Records    []inspectorCapture `json:"records"`
	NextCursor string             `json:"next_cursor"`
}

// readCaptures reads one page. The filter is applied here, so with one it reads on until the page is full; a HAR file
// takes every capture unless --limit was given. denied reports a refusal worth a fresh grant.
func readCaptures(ctx context.Context, daemon inspectorCaller, grant string, target inspectorTarget, options tunnelInspectOptions, limited bool) (page inspectorPage, denied bool, err error) {
	matches, _ := captureFilter(options.filter, time.Now())
	page.Records = []inspectorCapture{}
	most := options.limit
	if options.har != "" && !limited {
		most = math.MaxInt
	}
	cursor := options.cursor
	for {
		// A filter may leave out most of a page, so it asks for full ones.
		limit := most - len(page.Records)
		if options.filter != "" || limit > 100 {
			limit = 100
		}
		payload, status, err := daemon.do(ctx, grant, http.MethodGet, "/v1/inspector/records", nil, url.Values{"kind": {tunnelv1.Kind}, "resource": {target.resource}, "route": {target.route}, "cursor": {cursor}, "limit": {strconv.Itoa(limit)},
			"min_response_bytes": {strconv.FormatInt(options.minSize, 10)}, "min_request_bytes": {strconv.FormatInt(options.minBody, 10)}})
		if err != nil {
			return page, false, err
		}
		if status != http.StatusOK {
			// A resource whose capture was never enabled (or was purged) simply has no captures.
			if err := decodeInspectorDaemonError(status, payload); !inspectorNotEnabled(err) {
				return page, daemonDenied(status, payload), err
			}
			return page, false, nil
		}
		var read inspectorPage
		if err := decodeInspectorPayload(payload, &read); err != nil {
			return page, false, err
		}
		for index, record := range read.Records {
			if !matches(record) {
				continue
			}
			page.Records = append(page.Records, record)
			if len(page.Records) == most {
				if index < len(read.Records)-1 || read.NextCursor != "" {
					page.NextCursor = record.ID
				}
				return page, false, nil
			}
		}
		// A page that brings nothing new would be asked for again without end.
		if page.NextCursor = read.NextCursor; page.NextCursor == "" || page.NextCursor == cursor || options.filter == "" && options.har == "" {
			return page, false, nil
		}
		cursor = page.NextCursor
	}
}

func exportCaptures(command *cobra.Command, options tunnelInspectOptions, records []inspectorCapture) error {
	if err := writeCaptureHAR(options.har, records, options.secrets); err != nil {
		return fmt.Errorf("write the HAR file: %w", err)
	}
	noun := "captures"
	if len(records) == 1 {
		noun = "capture"
	}
	return tunnelOutput(command, map[string]any{"har": options.har, "captures": len(records)}, fmt.Sprintf("Wrote %d %s to %s", len(records), noun, options.har))
}

// localStart is when the request started in the viewer's time zone (--json keeps the captured UTC instant).
func localStart(record inspectorCapture) string {
	if record.StartedAt.IsZero() {
		return "-"
	}
	return record.StartedAt.Local().Format(time.RFC3339)
}

// replayMark tells a replay from live traffic: the capture it replayed follows the URL.
func replayMark(record inspectorCapture) string {
	if record.ReplayOf == "" {
		return ""
	}
	return "\treplay of " + record.ReplayOf
}

func tunnelReplayCommand() *cobra.Command {
	command := tunnelCommand("replay <tunnel> <capture-id>", "Send one captured HTTP request again, as it was or edited", cobra.ExactArgs(2), runTunnelReplay)
	command.Flags().String("route", "", "replay a capture from one route ID (required when the tunnel has several routes)")
	command.Flags().String("idempotency-key", "", "explicit idempotency key for safe retry (generated when omitted)")
	replayEditFlags(command)
	tunnelJSONFlag(command)
	return command
}

func runTunnelReplay(command *cobra.Command, args []string) error {
	if !validInspectorResourceID(args[0]) {
		return errors.New("tunnel argument is invalid")
	}
	clients, err := tunnelDependenciesOf(command.Context()).inspector(command)
	if err != nil {
		return err
	}
	if clients.close != nil {
		defer clients.close()
	}
	routeFlag, _ := command.Flags().GetString("route")
	target, err := resolveTunnelInspectorTarget(clients.ctx, clients.server, args[0], routeFlag, "replay")
	if err != nil {
		return err
	}
	return runInspectorReplay(command, clients, target, args[1])
}

func runInspectorReplay(command *cobra.Command, clients *inspectorClients, target inspectorTarget, captureID string) error {
	if strings.TrimSpace(captureID) == "" || len(captureID) > 256 || strings.ContainsAny(captureID, "\x00\r\n/") {
		return errors.New("capture argument is invalid")
	}
	key, _ := command.Flags().GetString("idempotency-key")
	if key == "" {
		generated, err := tunnelDependenciesOf(command.Context()).newKey()
		if err != nil {
			return err
		}
		key = generated
	}
	if len(key) > 256 || strings.TrimSpace(key) == "" {
		return errors.New("idempotency key is invalid")
	}
	edit, err := readReplayEdit(command)
	if err != nil {
		return err
	}
	replay := map[string]any{"resource_kind": tunnelv1.Kind, "resource_id": target.resource, "route_id": target.route, "capture_id": captureID, "idempotency_key": key}
	if edit != nil {
		replay["edit"] = edit
	}
	return withInspectorGrant(clients, target, "replay", func(ctx context.Context, grant string) (bool, error) {
		payload, status, err := clients.daemon.do(ctx, grant, http.MethodPost, "/v1/inspector/replay", replay, nil)
		if err != nil {
			_ = writeTunnelReplayResult(command, inspectorReplayResult{SideEffects: "unknown", ErrorCode: "transport_unavailable"}, key)
			return false, fmt.Errorf("replay outcome is unknown; recover with --idempotency-key %s: %w", key, err)
		}
		var result inspectorReplayResult
		if err := decodeInspectorPayload(payload, &result); err != nil {
			if status != http.StatusOK {
				return daemonDenied(status, payload), decodeInspectorDaemonError(status, payload)
			}
			_ = writeTunnelReplayResult(command, inspectorReplayResult{SideEffects: "unknown", ErrorCode: "invalid_response"}, key)
			return false, fmt.Errorf("replay outcome is unknown; recover with --idempotency-key %s: %w", key, err)
		}
		if status != http.StatusOK {
			daemonErr := decodeInspectorDaemonError(status, payload)
			// Ambiguous and other replay outcomes still carry the safe result:
			// show it before reporting the failure so the operator keeps the
			// operation ID for keyed recovery instead of blindly retrying.
			_ = writeTunnelReplayResult(command, result, key)
			return daemonDenied(status, payload), daemonErr
		}
		return false, writeTunnelReplayResult(command, result, key)
	})
}

func writeTunnelReplayResult(command *cobra.Command, result inspectorReplayResult, key string) error {
	result.IdempotencyKey = key
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(result)
	}
	summary := "Replay " + result.OperationID + ": origin responded " + strconv.Itoa(result.ResponseStatus)
	if result.ResponseStatus == 0 {
		summary = "Replay outcome is unknown"
	}
	lines := []string{
		summary,
		"Request: " + result.Method + " (same service only)",
		"Side effects: " + result.SideEffects,
		"Idempotency key: " + key + " (reuse it to recover this outcome; never retry with a new key after an ambiguous result)",
	}
	if !result.StartedAt.IsZero() {
		lines = append(lines, "Time: "+result.StartedAt.Local().Format(time.RFC3339)+" to "+result.FinishedAt.Local().Format(time.RFC3339))
	}
	if result.ReplayRecordID != "" {
		lines = append(lines, "Replay response stored as "+result.ReplayRecordID)
	} else {
		lines = append(lines, "Replay response was not stored (budget or disabled capture)")
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), strings.Join(lines, "\n"))
	return err
}

func issueInspectorCredential(ctx context.Context, client *api.Client, kind, resource, route, action string) (api.InspectorCredential, error) {
	return client.IssueInspectorCredential(ctx, kind, resource, route, action)
}

// inspectorPolicy is the capture a tunnel is set to. As in the console, a request whose bodies are kept can be replayed.
func inspectorPolicy(resource, route string, options tunnelInspectOptions) map[string]any {
	return map[string]any{
		"resource_kind": tunnelv1.Kind, "resource_id": resource, "route_id": route, "enabled": options.enable,
		"capture_request_body": options.withBody, "capture_response_body": options.withBody, "capture_raw": options.withRaw || options.withBody,
	}
}
