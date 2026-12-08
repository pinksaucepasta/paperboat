package machineguard

import (
	"context"
	"errors"
	"testing"
)

func stubApplyPolicy(t *testing.T, result error) *int {
	t.Helper()
	calls := 0
	previous := applyPolicy
	applyPolicy = func(context.Context, Config, []*guardedLease) error { calls++; return result }
	t.Cleanup(func() { applyPolicy = previous; directBind.Store(false) })
	return &calls
}

// A system guard (systemd, launchd, Windows service) never serves without its protection rules.
func TestSystemGuardFailsWhenProtectionRulesFail(t *testing.T) {
	stubApplyPolicy(t, errors.New("nft: not found"))
	g := &guardServer{cfg: Config{}}
	if err := g.applyRules(t.Context()); err == nil {
		t.Fatal("a system guard served without its protection rules")
	}
	if g.rulesSkipped || directBind.Load() {
		t.Fatal("a system guard marked its rules skipped")
	}
}

// The container guard (pb daemon --foreground) applies the rules when nft and CAP_NET_ADMIN are there.
func TestContainerGuardAppliesRulesWhenItCan(t *testing.T) {
	calls := stubApplyPolicy(t, nil)
	g := &guardServer{cfg: Config{Container: true}}
	if err := g.applyRules(t.Context()); err != nil || g.rulesSkipped || *calls != 1 {
		t.Fatalf("err=%v skipped=%v calls=%d", err, g.rulesSkipped, *calls)
	}
}

// Without nft or CAP_NET_ADMIN the container guard serves; it stops trying after the first failure.
func TestContainerGuardServesWithoutProtectionRules(t *testing.T) {
	calls := stubApplyPolicy(t, errors.New("nft: not found"))
	g := &guardServer{cfg: Config{Container: true}}
	for range 2 {
		if err := g.applyRules(t.Context()); err != nil {
			t.Fatalf("container guard failed without nft: %v", err)
		}
	}
	if !g.rulesSkipped || *calls != 1 || !directBind.Load() {
		t.Fatalf("skipped=%v calls=%d direct=%v", g.rulesSkipped, *calls, directBind.Load())
	}
}

// Once the container guard applied its rules, a later failure is an error, never a switch to direct binds.
func TestContainerGuardKeepsFailingAfterRulesWereApplied(t *testing.T) {
	stubApplyPolicy(t, nil)
	g := &guardServer{cfg: Config{Container: true}}
	if err := g.applyRules(t.Context()); err != nil {
		t.Fatal(err)
	}
	applyPolicy = func(context.Context, Config, []*guardedLease) error { return errors.New("nft: busy") }
	if err := g.applyRules(t.Context()); err == nil || g.rulesSkipped || directBind.Load() {
		t.Fatalf("err=%v skipped=%v direct=%v", err, g.rulesSkipped, directBind.Load())
	}
}
