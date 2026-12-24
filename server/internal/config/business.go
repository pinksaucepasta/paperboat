package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
)

// Business holds every changeable value of the Team plan's business features (PLAN F19):
// SSO and directory sync, the audit log and business billing. One place; nothing is copied.
type Business struct {
	// The Team plan's SSO and SCIM add-ons, in US cents per month; a year costs AddonYearlyMonths months. These are the only
	// place the prices are written: billing refuses a provider price that differs, and the marketing check reads them here.
	SSOAddonCents     int `json:"sso_addon_cents"`
	SCIMAddonCents    int `json:"scim_addon_cents"`
	SSOSCIMAddonCents int `json:"sso_scim_addon_cents"`
	AddonYearlyMonths int `json:"addon_yearly_months"`
	// SSOSession* bound a team's "SSO session length": how long an SSO sign-in keeps the team open.
	SSOSessionDefault time.Duration `json:"sso_session_default"`
	SSOSessionMin     time.Duration `json:"sso_session_min"`
	SSOSessionMax     time.Duration `json:"sso_session_max"`
	SSOExemptMax      int           `json:"sso_exempt_max"`

	AuditRetentionFree time.Duration `json:"audit_retention_free"`
	AuditRetentionPro  time.Duration `json:"audit_retention_pro"`
	AuditRetentionTeam time.Duration `json:"audit_retention_team"`
	AuditExportMaxRows int           `json:"audit_export_max_rows"`
	// AuditStream* bound delivery to a customer's SIEM destination.
	AuditStreamBatchBytes  int           `json:"audit_stream_batch_bytes"`
	AuditStreamBatchWindow time.Duration `json:"audit_stream_batch_window"`
	AuditStreamMaxBackoff  time.Duration `json:"audit_stream_max_backoff"`
	AuditStreamAlertAfter  time.Duration `json:"audit_stream_alert_after"`

	// FlowRetention* is how long each plan keeps network flow logs; 0 turns flow logs off for that plan (nothing is
	// stored). A plan never keeps flows longer than its audit events. FlowRowsPerMachineHour caps the rows one machine
	// adds per hour; past it rows are counted as not logged. Worst case at the cap: 1000 rows/h x 720 h = 720k rows,
	// about 300 MB per machine-month; a typical machine writes orders of magnitude fewer.
	FlowRetentionFree      time.Duration `json:"flow_retention_free"`
	FlowRetentionPro       time.Duration `json:"flow_retention_pro"`
	FlowRetentionTeam      time.Duration `json:"flow_retention_team"`
	FlowRowsPerMachineHour int           `json:"flow_rows_per_machine_hour"`
}

// AddonPriceCents is the price of a team add-on (sso, scim or sso_scim) for one interval (month or year); ok is false for an
// unknown add-on or interval.
func (b Business) AddonPriceCents(addon, interval string) (cents int64, ok bool) {
	monthly := map[string]int{"sso": b.SSOAddonCents, "scim": b.SCIMAddonCents, "sso_scim": b.SSOSCIMAddonCents}[addon]
	switch {
	case monthly == 0:
		return 0, false
	case interval == "month":
		return int64(monthly), true
	case interval == "year":
		return int64(monthly) * int64(b.AddonYearlyMonths), true
	}
	return 0, false
}

const day = 24 * time.Hour

// WithoutPlans is the configuration of a server without billing: everything is included. No plan's count, speed or shorter history
// applies; the safety ceilings that protect the server stay. The build decides it (app.New), never a setting.
func (c Config) WithoutPlans() Config {
	c.Billing.Limits.NoPlans = true
	c.EdgeIngressLimits.FreeRequests = edgelimits.FreeRequests{}
	b := &c.Business
	b.AuditRetentionFree, b.AuditRetentionPro = b.AuditRetentionTeam, b.AuditRetentionTeam
	b.FlowRetentionFree, b.FlowRetentionPro = b.FlowRetentionTeam, b.FlowRetentionTeam
	return c
}

func defaultBusiness() Business {
	return Business{
		SSOAddonCents: 10000, SCIMAddonCents: 10000, SSOSCIMAddonCents: 15000, AddonYearlyMonths: 10,
		SSOSessionDefault: 7 * day, SSOSessionMin: day, SSOSessionMax: 30 * day, SSOExemptMax: 5,
		AuditRetentionFree: 30 * day, AuditRetentionPro: 90 * day, AuditRetentionTeam: 365 * day,
		AuditExportMaxRows:    1_000_000,
		AuditStreamBatchBytes: 1 << 20, AuditStreamBatchWindow: 5 * time.Second,
		AuditStreamMaxBackoff: time.Hour, AuditStreamAlertAfter: time.Hour,
		FlowRetentionFree: 0, FlowRetentionPro: 30 * day, FlowRetentionTeam: 90 * day,
		FlowRowsPerMachineHour: 1000,
	}
}

// overlayLogDays is how long a server keeps its logs, set in days in the settings file. Each name sets every plan's time:
// a server without plans has one (WithoutPlans). Unset, it keeps the largest plan's: 365 days of audit log and 90 of
// network log.
func overlayLogDays(b *Business, lookup func(string) (string, bool)) error {
	set := func(name string, atLeast int, plans ...*time.Duration) (bool, error) {
		v, ok := lookup(name)
		if !ok || strings.TrimSpace(v) == "" {
			return false, nil
		}
		days, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || days < atLeast || days > 3650 {
			return false, fmt.Errorf("%s must be a number of days from %d to 3650", name, atLeast)
		}
		for _, plan := range plans {
			*plan = time.Duration(days) * day
		}
		return true, nil
	}
	audit, err := set("PAPERBOAT_AUDIT_LOG_DAYS", int(minimumAuditRetention/day), &b.AuditRetentionFree, &b.AuditRetentionPro, &b.AuditRetentionTeam)
	if err != nil {
		return err
	}
	network, err := set("PAPERBOAT_NETWORK_LOG_DAYS", 1, &b.FlowRetentionFree, &b.FlowRetentionPro, &b.FlowRetentionTeam)
	if err != nil {
		return err
	}
	if audit && !network { // a shorter audit log takes the network log with it
		b.FlowRetentionFree = min(b.FlowRetentionFree, b.AuditRetentionFree)
		b.FlowRetentionPro = min(b.FlowRetentionPro, b.AuditRetentionPro)
		b.FlowRetentionTeam = min(b.FlowRetentionTeam, b.AuditRetentionTeam)
	}
	return nil
}

// minimumAuditRetention matches the database guard in reject_audit_event_mutation: nothing
// younger than this can be deleted, so no plan may keep events for less.
const minimumAuditRetention = 30 * day

func (b Business) validate() error {
	var errs []error
	if b.SSOExemptMax < 0 {
		errs = append(errs, errors.New("business SSO exemption limit must not be negative"))
	}
	if b.SSOAddonCents < 1 || b.SCIMAddonCents < 1 || b.SSOSCIMAddonCents < 1 || b.AddonYearlyMonths < 1 {
		errs = append(errs, errors.New("business SSO and SCIM add-on prices must be positive"))
	}
	if b.SSOSessionMin < time.Hour || b.SSOSessionMin > b.SSOSessionDefault || b.SSOSessionDefault > b.SSOSessionMax {
		errs = append(errs, errors.New("business SSO session lengths must satisfy 1h <= min <= default <= max"))
	}
	if b.AuditRetentionFree < minimumAuditRetention || b.AuditRetentionPro < b.AuditRetentionFree || b.AuditRetentionTeam < b.AuditRetentionPro {
		errs = append(errs, errors.New("business audit retention must be at least 30 days and grow Free <= Pro <= Team"))
	}
	if b.AuditExportMaxRows < 1 || b.AuditStreamBatchBytes < 1<<10 || b.AuditStreamBatchWindow < time.Second || b.AuditStreamMaxBackoff < time.Minute || b.AuditStreamAlertAfter < time.Minute {
		errs = append(errs, errors.New("business audit export and stream bounds are too small"))
	}
	for _, r := range [][2]time.Duration{{b.FlowRetentionFree, b.AuditRetentionFree}, {b.FlowRetentionPro, b.AuditRetentionPro}, {b.FlowRetentionTeam, b.AuditRetentionTeam}} {
		if r[0] != 0 && (r[0] < time.Hour || r[0] > r[1]) {
			errs = append(errs, errors.New("business flow retention must be 0 (off) or between 1h and the same plan's audit retention (PAPERBOAT_NETWORK_LOG_DAYS cannot be more than PAPERBOAT_AUDIT_LOG_DAYS)"))
			break
		}
	}
	if b.FlowRowsPerMachineHour < 1 {
		errs = append(errs, errors.New("business flow rows per machine and hour must be positive"))
	}
	return errors.Join(errs...)
}
