package config

import (
	"testing"
	"time"
)

func TestBusinessDefaultsMatchTheUserDecisions(t *testing.T) {
	b := Default().Business
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	if b.AuditRetentionFree != 30*day || b.AuditRetentionPro != 90*day || b.AuditRetentionTeam != 365*day ||
		b.FlowRetentionFree != 0 || b.FlowRetentionPro != 30*day || b.FlowRetentionTeam != 90*day || b.FlowRowsPerMachineHour != 1000 {
		t.Fatalf("business defaults = %+v", b)
	}
}

func TestAServerWithoutPlansKeepsEveryLogTheSame(t *testing.T) {
	b := Default().WithoutPlans().Business
	if !b.OwnTimes || b.AuditRetentionFree != 365*day || b.AuditRetentionPro != 365*day || b.FlowRetentionFree != 90*day || b.FlowRetentionPro != 90*day {
		t.Fatalf("business without plans = %+v", b)
	}
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	if Default().Business.OwnTimes {
		t.Fatal("a server with plans takes its admin's times")
	}
}

// 0 is the switch that turns flow logs off for a plan.
func TestBusinessFlowRetentionZeroIsOff(t *testing.T) {
	b := defaultBusiness()
	b.FlowRetentionFree, b.FlowRetentionPro, b.FlowRetentionTeam = 0, 0, 0
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestAddonPricesAreTheUserDecision(t *testing.T) {
	b := Default().Business
	for _, c := range []struct {
		addon, interval string
		cents           int64
	}{
		{"sso", "month", 10000}, {"scim", "month", 10000}, {"sso_scim", "month", 15000},
		{"sso", "year", 100000}, {"scim", "year", 100000}, {"sso_scim", "year", 150000},
	} {
		if got, ok := b.AddonPriceCents(c.addon, c.interval); !ok || got != c.cents {
			t.Errorf("%s/%s = %d, %v; want %d", c.addon, c.interval, got, ok, c.cents)
		}
	}
	for _, c := range [][2]string{{"saml", "month"}, {"sso", "week"}, {"", "year"}} {
		if _, ok := b.AddonPriceCents(c[0], c[1]); ok {
			t.Errorf("%v accepted", c)
		}
	}
}

func TestBusinessValidationRejectsUnsafeValues(t *testing.T) {
	for name, edit := range map[string]func(*Business){
		"retention below the database guard": func(b *Business) { b.AuditRetentionFree = 7 * day },
		"pro shorter than free":              func(b *Business) { b.AuditRetentionPro = b.AuditRetentionFree - time.Hour },
		"free add-on":                        func(b *Business) { b.SSOAddonCents = 0 },
		"session default above max":          func(b *Business) { b.SSOSessionDefault = b.SSOSessionMax + time.Hour },
		"flows kept longer than audit":       func(b *Business) { b.FlowRetentionPro = b.AuditRetentionPro + time.Hour },
		"negative flow retention":            func(b *Business) { b.FlowRetentionFree = -time.Hour },
		"no flow row budget":                 func(b *Business) { b.FlowRowsPerMachineHour = 0 },
	} {
		b := defaultBusiness()
		edit(&b)
		if b.validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
