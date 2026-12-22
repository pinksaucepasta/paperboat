// Package tunneldispatch asks an online machine to create a tunnel for its own person, live, for the console. The machine
// creates it with its own signed request to POST /v1/tunnels, exactly as `pb tunnel create` on that machine does; nothing
// is created here. The request goes over the machine's runtime ingress with a short single-use credential that is bound
// to the machine, the person and the exact request body.
package tunneldispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	credentialLifetime = 90 * time.Second
	maxAnswer          = 32 << 10
)

var (
	ErrInvalidConfiguration = errors.New("tunnel dispatcher configuration is invalid")
	// ErrMachineOffline: the machine is not online, is not the person's own, or may not publish in the workspace.
	ErrMachineOffline = errors.New("tunnel machine is offline")
	// ErrMachineUnreachable: the machine did not answer, or answered something unusable. It may have created the tunnel;
	// asking again with the same idempotency key answers the same tunnel.
	ErrMachineUnreachable = errors.New("tunnel machine is unreachable")
)

// Refusal is the control plane's own answer to the machine's create request, as the machine passed it on.
type Refusal struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (r *Refusal) Error() string { return "tunnel create refused: " + r.Code }

type Request struct {
	ActorID        string
	MachineID      string
	TeamID         string // the selected team workspace, empty for Personal
	IdempotencyKey string
	RequestID      string
	CorrelationID  string
	Body           []byte // the POST /v1/tunnels document
}

type Config struct {
	DB     *db.DB
	Signer *mint.Provider
	Issuer string
	Client *http.Client
}

type route struct{ EnvironmentID, BaseURL string }

type Dispatcher struct {
	db      *db.DB
	signer  *mint.Provider
	issuer  string
	client  *http.Client
	resolve func(context.Context, Request) (route, error)
}

func New(config Config) (*Dispatcher, error) {
	if config.DB == nil || config.Signer == nil || config.Client == nil || strings.TrimSpace(config.Issuer) == "" {
		return nil, ErrInvalidConfiguration
	}
	// A redirect would forward a one-shot credential to another host.
	client := *config.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("tunnel dispatch redirect rejected") }
	d := &Dispatcher{db: config.DB, signer: config.Signer, issuer: strings.TrimSpace(config.Issuer), client: &client}
	d.resolve = d.resolveRoute
	return d, nil
}

// environment is the machine's environment when the person may create tunnels on it: it is their own enrolment, which is
// whose name the machine's proof carries, it may publish in the selected workspace, and it is online.
func (d *Dispatcher) environment(ctx context.Context, request Request) (string, error) {
	var environment string
	err := d.db.SQL().QueryRowContext(ctx, `SELECT m.environment_id FROM paperboat.user_machines m
 WHERE m.id=$1 AND m.user_id=$2 AND paperboat.workspace_publisher_host_capability_allowed($2,NULLIF($3,''),m.id,'tunnel_manage')
  AND m.state='online' AND m.seat_state='occupied' AND m.online AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.disconnected_at IS NULL`,
		request.MachineID, request.ActorID, request.TeamID).Scan(&environment)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrMachineOffline
	}
	return environment, err
}

// resolveRoute is the machine's runtime ingress.
func (d *Dispatcher) resolveRoute(ctx context.Context, request Request) (route, error) {
	environment, err := d.environment(ctx, request)
	if err != nil {
		return route{}, err
	}
	found := route{EnvironmentID: environment}
	helper, err := d.db.Queries().GetActiveHelperRouteForMachine(ctx, dbsqlc.GetActiveHelperRouteForMachineParams{MachineID: request.MachineID, AccountID: request.ActorID})
	if errors.Is(err, sql.ErrNoRows) {
		return route{}, ErrMachineOffline
	}
	if err != nil {
		return route{}, err
	}
	if found.BaseURL, err = runtimeattachment.IngressURL(ctx, d.db, found.EnvironmentID, helper.PublicHost); err != nil {
		return route{}, errors.Join(ErrMachineUnreachable, err)
	}
	return found, nil
}

// Create has the machine create the tunnel and returns the tunnel's ID.
func (d *Dispatcher) Create(ctx context.Context, request Request) (string, error) {
	if d == nil || request.ActorID == "" || request.MachineID == "" || request.IdempotencyKey == "" || len(request.Body) == 0 {
		return "", ErrInvalidConfiguration
	}
	found, err := d.resolve(ctx, request)
	if err != nil {
		return "", err
	}
	endpoint, err := url.Parse(strings.TrimRight(found.BaseURL, "/"))
	if err != nil || endpoint.Scheme != "https" && endpoint.Scheme != "http" || endpoint.Host == "" || endpoint.User != nil || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return "", errors.Join(ErrMachineUnreachable, errors.New("machine route is invalid"), err)
	}
	endpoint.Path = "/v1/tunnel-creates"
	operation, now, digest := "operation_"+uuid.NewString(), time.Now().UTC(), sha256.Sum256(request.Body)
	token, err := admission.Sign(d.signer, mint.CredentialInput{
		Issuer: d.issuer, Audience: "paperboat-machine", Subject: request.ActorID, JTI: "token_" + uuid.NewString(), IssuedAt: now, ExpiresAt: now.Add(credentialLifetime),
		CredentialClass: "tunnel_create", Scopes: []string{"tunnel:create"}, EnvironmentID: found.EnvironmentID, AccountID: request.ActorID, MachineID: request.MachineID,
		UserID: request.ActorID, ActorID: request.ActorID, OperationID: operation, IdempotencyKey: request.IdempotencyKey, RequestHash: hex.EncodeToString(digest[:]),
		RequestID: request.RequestID, CorrelationID: request.CorrelationID,
	})
	if err != nil {
		return "", errors.Join(ErrMachineUnreachable, errors.New("credential could not be signed"))
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(request.Body))
	if err != nil {
		return "", errors.Join(ErrMachineUnreachable, err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+token)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("X-Paperboat-Operation-Id", operation)
	httpRequest.Header.Set("Idempotency-Key", request.IdempotencyKey)
	httpRequest.Header.Set("Cache-Control", "no-store")
	if reference := supportref.FromContext(ctx); reference != "" {
		httpRequest.Header.Set(supportref.Header, reference)
	}
	response, err := d.client.Do(httpRequest)
	if err != nil {
		slog.WarnContext(ctx, "tunnel create did not reach the machine", "machine_id", request.MachineID, "error", err.Error())
		return "", errors.Join(ErrMachineUnreachable, err)
	}
	defer response.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxAnswer+1))
	id, err := decodeAnswer(response.StatusCode, raw)
	if readErr != nil || len(raw) > maxAnswer {
		err = errors.Join(ErrMachineUnreachable, errors.New("machine answer is unreadable"), readErr)
	}
	if errors.Is(err, ErrMachineUnreachable) {
		slog.WarnContext(ctx, "tunnel create refused by the machine", "machine_id", request.MachineID, "status", response.StatusCode, "error", err.Error())
	}
	return id, err
}

var refusalCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// decodeAnswer reads the machine's answer: the created tunnel's ID, or the refusal its create request got. A refusal is
// only believed as a client error with a well-formed code; anything else is a machine that could not do it.
func decodeAnswer(status int, raw []byte) (string, error) {
	var answer struct {
		TunnelID string `json:"tunnel_id"`
		Error    *struct {
			Status  int            `json:"status"`
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return "", errors.Join(ErrMachineUnreachable, errors.New("machine answer is not JSON"))
	}
	if status == http.StatusOK && answer.TunnelID != "" && answer.Error == nil {
		return answer.TunnelID, nil
	}
	if status == http.StatusUnprocessableEntity && answer.Error != nil && answer.Error.Status >= 400 && answer.Error.Status < 500 && answer.Error.Status != http.StatusUnauthorized && refusalCode.MatchString(answer.Error.Code) && answer.Error.Message != "" && len(answer.Error.Message) <= 1000 {
		return "", &Refusal{Status: answer.Error.Status, Code: answer.Error.Code, Message: answer.Error.Message, Details: answer.Error.Details}
	}
	return "", errors.Join(ErrMachineUnreachable, errors.New("machine answered without a tunnel"))
}
