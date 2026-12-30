package tunneldispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// ErrTerminalDenied reports that the machine is not the person's own, or they may not open a terminal on it, so they may
// not set up its config sync from the console either.
var ErrTerminalDenied = errors.New("the person may not open a terminal on this machine")

var configPlan = call{path: "/v1/config-plans", class: "config_plan", scope: "config:plan", maxAnswer: configsync.MaxPlanBytes, environment: (*Dispatcher).terminalEnvironment}

// teamConfigPlan is configPlan for what a team's policy starts: the control plane decided it, so no person's right to the
// machine is asked. The machine must still be online and enrolled for the account the credential names.
var teamConfigPlan = call{path: configPlan.path, class: configPlan.class, scope: configPlan.scope, maxAnswer: configPlan.maxAnswer, environment: (*Dispatcher).enrolledEnvironment}

// PlanTeamConfigSync is PlanConfigSync for config sync a team's policy starts.
func (d *Dispatcher) PlanTeamConfigSync(ctx context.Context, account, machineID string, document configsync.PlanRequest) (configsync.Plan, error) {
	return d.planConfigSync(ctx, Request{ActorID: account, MachineID: machineID, RequestID: uuid.NewString(), CorrelationID: uuid.NewString()}, document, teamConfigPlan)
}

func (d *Dispatcher) enrolledEnvironment(ctx context.Context, request Request) (string, error) {
	var environment string
	err := d.db.SQL().QueryRowContext(ctx, `SELECT environment_id FROM paperboat.live_user_machines
 WHERE id=$1 AND user_id=$2 AND online AND state='online' AND seat_state='occupied' AND disconnected_at IS NULL`, request.MachineID, request.ActorID).Scan(&environment)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrMachineOffline
	}
	return environment, err
}

// PlanConfigSync has the person's own online machine work out its config sync with its own file. The machine sets the
// asked direction in that file; the control plane saves the answer (controlplane.StartSync).
func (d *Dispatcher) PlanConfigSync(ctx context.Context, request Request, document configsync.PlanRequest) (configsync.Plan, error) {
	return d.planConfigSync(ctx, request, document, configPlan)
}

func (d *Dispatcher) planConfigSync(ctx context.Context, request Request, document configsync.PlanRequest, asked call) (configsync.Plan, error) {
	body, err := json.Marshal(document)
	if err != nil {
		return configsync.Plan{}, err
	}
	request.Body, request.IdempotencyKey = body, uuid.NewString()
	status, raw, err := d.send(ctx, request, asked)
	if err != nil {
		return configsync.Plan{}, err
	}
	plan, err := decodePlan(status, raw)
	logFailure(ctx, request, asked, status, err)
	return plan, err
}

func decodePlan(status int, raw []byte) (configsync.Plan, error) {
	var answer struct {
		Plan  *configsync.Plan `json:"plan"`
		Error *machineError    `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return configsync.Plan{}, errors.Join(ErrMachineUnreachable, errors.New("machine answer is not JSON"))
	}
	if status == http.StatusOK && answer.Plan != nil && answer.Error == nil {
		return *answer.Plan, nil
	}
	if refusal := answer.Error.refusal(status); refusal != nil {
		return configsync.Plan{}, refusal
	}
	return configsync.Plan{}, errors.Join(ErrMachineUnreachable, errors.New("machine answered without a plan"))
}

// terminalEnvironment is the environment of the person's own online machine they may open a terminal on. It does not look
// at the selected workspace: a machine's owner sets up its config sync from Personal, also when a team reaches it.
func (d *Dispatcher) terminalEnvironment(ctx context.Context, request Request) (string, error) {
	asked := dbsqlc.GetUserMachineForCapabilityParams{ID: request.MachineID, UserID: request.ActorID, Capability: "terminal"}
	machine, err := d.db.Queries().GetUserMachineForCapability(ctx, asked)
	if err != nil {
		if err = machineaccess.Refusal(ctx, d.db.Queries(), asked, err); errors.Is(err, sql.ErrNoRows) {
			return "", ErrTerminalDenied
		}
		return "", err
	}
	if machine.UserID != request.ActorID {
		return "", ErrTerminalDenied
	}
	if machine.State != "online" || !machine.Online || machine.SeatState != "occupied" || machine.RevokedAt.Valid || machine.DisconnectedAt.Valid {
		return "", ErrMachineOffline
	}
	return machine.EnvironmentID, nil
}
