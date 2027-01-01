package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	wire "github.com/pinksaucepasta/paperboat/shared/configsync"
)

const (
	// ConfigPlanCapability admits the control plane's request to work out this machine's config sync once.
	ConfigPlanCapability = "config.plan.v1"
	// configPlanTimeout ends before the control plane stops waiting for this machine.
	configPlanTimeout = 12 * time.Second
)

// ConfigPlanner is configsync.PlanForConsole with this machine's own file and folders.
type ConfigPlanner func(context.Context, wire.PlanRequest) (wire.Plan, error)

// NewConfigPlanHandler serves POST /v1/config-plans: the person this machine belongs to starts config sync in the web
// console, or changes its repository or direction.
func NewConfigPlanHandler(authorizer AuthorizerFactory, machineID string, plan ConfigPlanner) (http.Handler, error) {
	if machineID = strings.TrimSpace(machineID); authorizer == nil || machineID == "" || plan == nil {
		return nil, errors.New("invalid config plan handler configuration")
	}
	return personRequest{authorizer, machineID, ConfigPlanCapability, "config_plan", wire.MaxPlanBytes}.handler(func(writer http.ResponseWriter, request *http.Request, body []byte, _ auth.Claims) {
		var asked wire.PlanRequest
		if decodeStrict(body, &asked) != nil {
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(request.Context(), configPlanTimeout)
		defer cancel()
		planned, err := plan(ctx, asked)
		status, answer := http.StatusOK, any(map[string]any{"plan": planned})
		var refused *configsync.PlanRefusal
		switch {
		case errors.As(err, &refused):
			status, answer = http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"status": http.StatusConflict, "code": "config_sync_refused", "message": refused.Message}}
		case err != nil:
			errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "config", "config_plan", "config_sync_failed", err)
			status, answer = http.StatusBadGateway, map[string]any{"error": map[string]any{"code": "config_plan_failed", "message": "The machine could not work out its config sync."}}
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		writer.WriteHeader(status)
		_ = json.NewEncoder(writer).Encode(answer)
	}), nil
}
