// Package doctor runs the checks behind pb doctor and builds its report from fixed words, never from raw error text.
package doctor

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

const SchemaV1 = "paperboat.doctor/v1"

const (
	StatusPass        = "pass"
	StatusWarning     = "warning"
	StatusFail        = "fail"
	StatusUnavailable = "unavailable"
	// StatusPending is a check whose subject is still starting (the local daemon before its first
	// state); it is not a fault, and the report's overall is "starting" when nothing else is wrong.
	StatusPending = "pending"
)

var safeIdentifier = lazyre.New(`^[a-z0-9][a-z0-9_.:-]{0,127}$`)

type Check struct {
	Category string `json:"category"`
	Code     string `json:"code"`
	Status   string `json:"status"`
	Summary  string `json:"summary"`
	Recovery string `json:"recovery,omitempty"`
	// Fix is the one command that fixes a problem, copy-pasteable; empty when no command does.
	Fix          string `json:"fix,omitempty"`
	SelectedPath string `json:"selected_path,omitempty"`
}

type Machine struct {
	ID    string `json:"id"`
	Alias string `json:"alias"`
}

type Report struct {
	Schema        string    `json:"schema"`
	CorrelationID string    `json:"correlation_id"`
	CheckedAt     time.Time `json:"checked_at"`
	Overall       string    `json:"overall"`
	Machine       *Machine  `json:"machine,omitempty"`
	// HomeRelay is the relay the local machine advertises as its home (the selected one), from the daemon's snapshot.
	HomeRelay *HomeRelay `json:"home_relay,omitempty"`
	Checks    []Check    `json:"checks"`
	// NeedsAction is true when a check is a warning or a failure: pb doctor then exits 1.
	NeedsAction bool   `json:"needs_action"`
	Version     string `json:"version,omitempty"`
	OS          string `json:"os,omitempty"`
	Arch        string `json:"arch,omitempty"`
	Server      string `json:"server,omitempty"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
	// StartedService is true when --repair started a background service that was not running.
	StartedService bool `json:"started_service,omitempty"`
	// LastSetupFailure is the latest failed install/sign-in/pairing command on this computer, from local state.
	LastSetupFailure *SetupFailure `json:"last_setup_failure,omitempty"`
}

// SetupFailure holds only fixed-vocabulary fields: no error text.
type SetupFailure struct {
	At               time.Time `json:"at"`
	Operation        string    `json:"operation"`
	Stage            string    `json:"stage,omitempty"`
	Cause            string    `json:"cause,omitempty"`
	ReadinessProbe   string    `json:"readiness_probe,omitempty"`
	SupportReference string    `json:"support_reference,omitempty"`
}

// Finish derives the report's state from its checks.
func (r *Report) Finish() {
	r.Overall = overall(r.Checks)
	r.NeedsAction = needsAction(r.Overall)
}

func needsAction(state string) bool { return oneOf(state, "degraded", "unhealthy") }

// HomeRelay names the home relay by its region only: users see regions, never relay node ids.
type HomeRelay struct {
	Region string `json:"region,omitempty"`
}

func (r Report) Validate() error {
	if r.Schema != SchemaV1 || !safeIdentifier.MatchString(r.CorrelationID) || r.CheckedAt.IsZero() || !oneOf(r.Overall, "healthy", "starting", "degraded", "unhealthy") || len(r.Checks) == 0 || len(r.Checks) > 64 {
		return errors.New("invalid doctor report")
	}
	if r.HomeRelay != nil && (r.HomeRelay.Region != "" && !safeText(r.HomeRelay.Region, 128)) {
		return errors.New("invalid doctor home relay")
	}
	if r.Machine != nil && (!safeIdentifier.MatchString(r.Machine.ID) || !safeText(r.Machine.Alias, 256)) {
		return errors.New("invalid doctor machine")
	}
	if f := r.LastSetupFailure; f != nil {
		for _, value := range []string{f.Stage, f.Cause, f.ReadinessProbe, f.SupportReference} {
			if value != "" && !safeIdentifier.MatchString(value) {
				return errors.New("invalid doctor setup failure")
			}
		}
		if f.At.IsZero() || !safeIdentifier.MatchString(f.Operation) {
			return errors.New("invalid doctor setup failure")
		}
	}
	previous := ""
	seen := make(map[string]bool, len(r.Checks))
	for _, check := range r.Checks {
		if err := check.Validate(); err != nil || seen[check.Code] || previous > check.Code {
			return errors.New("invalid doctor checks")
		}
		seen[check.Code] = true
		previous = check.Code
	}
	if r.Overall != overall(r.Checks) || r.NeedsAction != needsAction(r.Overall) {
		return errors.New("invalid doctor overall state")
	}
	return nil
}

func (c Check) Validate() error {
	if !safeIdentifier.MatchString(c.Category) || !safeIdentifier.MatchString(c.Code) || !oneOf(c.Status, StatusPass, StatusPending, StatusWarning, StatusFail, StatusUnavailable) || !safeText(c.Summary, 512) || c.Recovery != "" && !safeText(c.Recovery, 512) || c.Fix != "" && !safeText(c.Fix, 256) {
		return errors.New("invalid doctor check")
	}
	if (c.Status == StatusFail || c.Status == StatusWarning) && c.Recovery == "" {
		return errors.New("doctor warning or failure requires recovery")
	}
	if c.SelectedPath != "" && (c.Code != "peer_reachability" || !oneOf(c.SelectedPath, "direct", "regional_relay", "unknown")) {
		return errors.New("invalid doctor transport evidence")
	}
	return nil
}

func normalize(checks []Check) ([]Check, error) {
	result := append([]Check(nil), checks...)
	sort.Slice(result, func(i, j int) bool { return result[i].Code < result[j].Code })
	for index := range result {
		if err := result[index].Validate(); err != nil {
			return nil, err
		}
		if index > 0 && result[index-1].Code == result[index].Code {
			return nil, errors.New("duplicate doctor check")
		}
	}
	return result, nil
}

// overall ignores StatusUnavailable: what could not be observed is not a problem with this computer.
func overall(checks []Check) string {
	state := "healthy"
	for _, check := range checks {
		switch check.Status {
		case StatusFail:
			return "unhealthy"
		case StatusWarning:
			state = "degraded"
		case StatusPending:
			if state == "healthy" {
				state = "starting"
			}
		}
	}
	return state
}

func oneOf(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func safeText(value string, maximum int) bool {
	value = strings.TrimSpace(value)
	return value != "" && len(value) <= maximum && !strings.ContainsAny(value, "\x00\r\n")
}
