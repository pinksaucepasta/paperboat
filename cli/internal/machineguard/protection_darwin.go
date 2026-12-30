//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

var darwinPlatform struct {
	sync.Mutex
	stateDir   string
	aliased    bool   // the guard put redirectListenIP on lo0 (the journal)
	ssh        string // the nat rules of the managed SSH connections (applySSHSources)
	sshApplied string // the same as pfctl printed them after they were loaded; "" when there are none
	applied    string // the anchor's rules as pfctl printed them after the last apply; "" when none succeeded
	// pfGeneration as it was before the last whole check that found the policy intact; "" when none did since an apply.
	verified   string
	verifiedAt time.Time
}

// darwinRecheck is how long protectionIntact takes an unchanged pfGeneration for an unchanged policy. The kernel moves a
// ticket on every change pfctl can make; the whole check once a minute covers one that ends on an old ticket (an anchor
// removed and made again counts from the start).
const darwinRecheck = time.Minute

// darwinAliasJournal is there while redirectListenIP on lo0 is the guard's: a restart then takes it over or removes it, also
// after a crash.
func darwinAliasJournal(stateDir string) string { return filepath.Join(stateDir, "lo0-address") }

func darwinLoadAlias(cfg Config) error {
	_, err := os.Stat(darwinAliasJournal(cfg.StateDir))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	darwinPlatform.stateDir, darwinPlatform.aliased = cfg.StateDir, err == nil
	return nil
}

// darwinAliasExists reports whether address is configured: only then can a socket bind it. Listing lo0's addresses
// per listener (ifconfig, or the routing socket) grows with the machines.
func darwinAliasExists(address string) (bool, error) {
	probe, err := net.ListenPacket("udp4", net.JoinHostPort(address, "0"))
	if errors.Is(err, syscall.EADDRNOTAVAIL) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, probe.Close()
}
func darwinEnsureAlias(ctx context.Context) error {
	darwinPlatform.Lock()
	defer darwinPlatform.Unlock()
	return darwinEnsureAliasLocked(ctx)
}

// darwinEnsureAliasLocked puts redirectListenIP on lo0; another program can have removed it since.
func darwinEnsureAliasLocked(ctx context.Context) error {
	exists, err := darwinAliasPresent(redirectListenIP)
	if err != nil {
		return err
	}
	if exists && !darwinPlatform.aliased {
		return errors.New("protected address is configured by another owner")
	}
	if exists {
		return nil
	}
	// Journal before mutation: restart can clean up even after process death.
	if err := darwinWrite(darwinAliasJournal(darwinPlatform.stateDir), []byte(redirectListenIP+"\n"), 0600); err != nil {
		return err
	}
	darwinPlatform.aliased = true
	_, err = darwinRun(ctx, "", "/sbin/ifconfig", "lo0", "alias", redirectListenIP, "netmask", "255.255.255.255")
	return err
}

// darwinRemoveAliasLocked takes the guard's address off lo0.
func darwinRemoveAliasLocked(ctx context.Context) error {
	if !darwinPlatform.aliased {
		return nil
	}
	exists, err := darwinAliasPresent(redirectListenIP)
	if err != nil {
		return err
	}
	if exists {
		if _, err := darwinRun(ctx, "", "/sbin/ifconfig", "lo0", "-alias", redirectListenIP); err != nil {
			return err
		}
	}
	if err := os.Remove(darwinAliasJournal(darwinPlatform.stateDir)); err != nil && !os.IsNotExist(err) {
		return err
	}
	darwinPlatform.aliased = false
	return nil
}

func applyProtection(ctx context.Context, cfg Config, leases []*guardedLease) error {
	darwinPlatform.Lock()
	defer darwinPlatform.Unlock()
	darwinPlatform.applied, darwinPlatform.verified = "", ""
	if err := darwinApplyLocked(ctx, cfg, leases); err != nil {
		return err
	}
	applied, err := darwinAnchorRules(ctx)
	if err != nil {
		return darwinStep("read back the Paperboat PF anchor", err)
	}
	darwinPlatform.applied = applied
	return nil
}

// protectionIntact reports whether the policy the last apply installed is still in force, without changing PF: the
// anchor's rules as applied, the root filter and translation rules reaching it, PF enabled, and the one lo0 alias the
// leases listen on. Another program reloading PF (pfctl -f /etc/pf.conf, -F all, -d) changes one of them.
// The PF part starts pfctl only when pfGeneration moved: this runs every policyCheckInterval on an idle machine.
func protectionIntact(ctx context.Context, _ Config, leases []*guardedLease) (bool, error) {
	darwinPlatform.Lock()
	defer darwinPlatform.Unlock()
	if darwinPlatform.applied == "" {
		return false, nil
	}
	// Read before the rules, so a change during the check makes the next one read them again.
	generation, generationErr := pfGeneration()
	if generationErr != nil || generation != darwinPlatform.verified || time.Since(darwinPlatform.verifiedAt) >= darwinRecheck {
		darwinPlatform.verified = ""
		if intact, err := darwinPolicyIntactLocked(ctx); err != nil || !intact {
			return false, err
		}
		if generationErr == nil {
			darwinPlatform.verified, darwinPlatform.verifiedAt = generation, time.Now()
		}
	}
	if len(leases) == 0 {
		return true, nil
	}
	return darwinAliasPresent(redirectListenIP)
}

// darwinPolicyIntactLocked is the PF part of protectionIntact, read with pfctl.
func darwinPolicyIntactLocked(ctx context.Context) (bool, error) {
	anchor, err := darwinAnchorRules(ctx)
	if err != nil || anchor != darwinPlatform.applied {
		return false, err
	}
	if darwinPlatform.sshApplied != "" {
		if ssh, err := darwinSSHRules(ctx); err != nil || ssh != darwinPlatform.sshApplied {
			return false, err
		}
	}
	// The apply's own root check: a hook still there, lo0 not skipped, no earlier rule or anchor that bypasses it.
	if needHook, err := darwinValidate(ctx); err != nil || needHook {
		return false, err
	}
	nat, err := darwinRun(ctx, "", "/sbin/pfctl", "-s", "nat")
	if err != nil || darwinMissingTranslationHooks(string(nat), darwinAnchor) != "" {
		return false, err
	}
	info, err := darwinRun(ctx, "", "/sbin/pfctl", "-s", "info")
	if err != nil || !strings.Contains(string(info), "Status: Enabled") {
		return false, err
	}
	return true, nil
}

// darwinValidate is darwinValidatePolicy, darwinAliasPresent the check's alias probe and darwinTranslationHooks
// darwinEnsureTranslationHooks; tests replace them.
var (
	darwinValidate         = darwinValidatePolicy
	darwinAliasPresent     = darwinAliasExists
	darwinTranslationHooks = darwinEnsureTranslationHooks
)

// darwinAnchorRules is the guard anchor's filter and translation rules as PF holds them.
func darwinAnchorRules(ctx context.Context) (string, error) {
	filter, err := darwinRun(ctx, "", "/sbin/pfctl", "-a", darwinAnchor, "-sr")
	if err != nil {
		return "", err
	}
	nat, err := darwinRun(ctx, "", "/sbin/pfctl", "-a", darwinAnchor, "-s", "nat")
	if err != nil {
		return "", err
	}
	return pfNoise.ReplaceAllString(string(filter)+"\x00"+string(nat), ""), nil
}

func darwinApplyLocked(ctx context.Context, cfg Config, leases []*guardedLease) error {
	if err := darwinLoadAlias(cfg); err != nil {
		return darwinStep("read the lo0 address journal", err)
	}
	needHook, err := darwinValidate(ctx)
	if err != nil {
		return darwinStep("check the PF root ruleset", err)
	}
	rules, err := darwinRules(ctx, leases, protectedLoopbackCIDRs()...)
	if err != nil {
		return darwinStep("build the PF rules", err)
	}
	if _, err = darwinRun(ctx, rules, "/sbin/pfctl", "-a", darwinAnchor, "-f", "-"); err != nil {
		return darwinStep("load the Paperboat PF anchor", err)
	}
	if err = darwinLoadSSHRulesLocked(ctx, darwinPlatform.ssh); err != nil {
		return darwinStep("load the managed SSH PF rules", err)
	}
	if needHook {
		if err = darwinInstallHook(ctx); err != nil {
			return darwinStep("add the Paperboat anchor to the PF root ruleset", err)
		}
	}
	if err = darwinTranslationHooks(ctx); err != nil {
		return darwinStep("add the Paperboat anchor to the PF translation rules", err)
	}
	status, err := darwinRun(ctx, "", "/sbin/pfctl", "-s", "info")
	if err != nil {
		return darwinStep("read the PF status", err)
	}
	if !strings.Contains(string(status), "Status: Enabled") {
		output, err := darwinRun(ctx, "", "/sbin/pfctl", "-E")
		if err != nil {
			return darwinStep("enable PF", err)
		}
		token := ""
		for _, line := range strings.Split(string(output), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "Token :") {
				token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "Token :"))
			}
		}
		if token == "" {
			return darwinStep("enable PF", errors.New("PF enable reference was not returned"))
		}
		if err = darwinWrite(filepath.Join(cfg.StateDir, "pf-enable-token"), []byte(token), 0600); err != nil {
			// The token comes from -E, so it cannot be written first: release it now, or retire never can (-X).
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_, releaseErr := darwinRun(releaseCtx, "", "/sbin/pfctl", "-X", token)
			cancel()
			return darwinStep("record the PF enable reference", errors.Join(err, releaseErr))
		}
	}
	if len(leases) > 0 {
		if err = darwinEnsureAliasLocked(ctx); err != nil {
			return darwinStep("put the listen address "+redirectListenIP+" on lo0", err)
		}
		return nil
	}
	if !darwinPlatform.aliased {
		return nil
	}
	// No listener is left: end every machine connection's state, and nothing else's, before the address goes.
	if _, err = darwinRun(ctx, "", "/sbin/pfctl", "-k", "0.0.0.0/0", "-k", machineloopback.DefaultCIDR); err == nil {
		err = darwinRemoveAliasLocked(ctx)
	}
	if err != nil {
		return darwinStep("take the listen address "+redirectListenIP+" off lo0", err)
	}
	return nil
}

func darwinStep(step string, err error) error {
	return fmt.Errorf("machine guard could not %s: %w", step, err)
}

// retirePlatform is the guard's stop: launchd kills it 20 s after SIGTERM, closeOwned included.
func retirePlatform(cfg Config) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	darwinPlatform.Lock()
	defer darwinPlatform.Unlock()
	// All controller DNS and service sockets have stopped before this hook. macOS
	// does not route unused 127/8 addresses to loopback, so removing the address is
	// an additional crash/reboot barrier independent of the retained PF denial.
	if err := errors.Join(darwinLoadAlias(cfg), darwinRemoveAliasLocked(ctx)); err != nil {
		return
	}
	tokenPath := filepath.Join(cfg.StateDir, "pf-enable-token")
	if token, err := os.ReadFile(tokenPath); err == nil {
		value := strings.TrimSpace(string(token))
		if value != "" {
			if _, err = darwinRun(ctx, "", "/sbin/pfctl", "-X", value); err != nil {
				return
			}
		}
		_ = os.Remove(tokenPath)
	}
}

// PF evaluates `quick` matches in order, so Paperboat's quick rules for the protected range decide first when
// the root ruleset reaches the guard's anchor before any other quick rule. An administrator's own pf.conf and
// third-party firewalls are normal: rules AFTER the guard's anchor never see protected traffic, so they are
// accepted; a quick rule BEFORE it could bypass protection and is named in the error. A root ruleset without
// the Apple wildcard anchor gets a hook for the guard's own anchor added at its top (darwinInstallHook), and
// every other user rule stays as it is.
func darwinValidatePolicy(ctx context.Context) (needHook bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "/sbin/pfctl", args...).Output()
		if err != nil {
			return "", fmt.Errorf("inspect PF protection policy: %w", err)
		}
		return string(out), nil
	}
	root, err := query("-sr")
	if err != nil {
		return false, err
	}
	interfaces, err := query("-v", "-s", "Interfaces", "-i", "lo0")
	if err != nil {
		return false, err
	}
	anchors := ""
	if hook, _, _ := parseDarwinRoot(root, darwinAnchor); hook == appleHook {
		if anchors, err = query("-a", "com.apple", "-s", "Anchors"); err != nil {
			return false, err
		}
	}
	budget := 64
	return validateDarwinPolicy(root, interfaces, anchors, darwinAnchor,
		func(anchor string) error { return darwinEarlierAnchorOK(query, anchor, &budget, 0, darwinRulesEmpty) },
		func(anchor string) error { return darwinEarlierAnchorOK(query, anchor, &budget, 0, darwinRulesNoQuick) })
}

// darwinInstallHook reloads only the root FILTER rules (-R) with the guard's anchor first: NAT, options and
// every user rule are kept as they are.
func darwinInstallHook(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "/sbin/pfctl", "-sr").Output()
	if err != nil {
		return fmt.Errorf("read the PF root ruleset: %w", err)
	}
	_, err = darwinRun(ctx, darwinInsertHook(string(out), darwinAnchor), "/sbin/pfctl", "-R", "-f", "-")
	return err
}

// darwinEnsureTranslationHooks makes the root translation rules reach the anchor's rdr rules (the leases) and nat rules
// (managed SSH): macOS's pf.conf does with rdr-anchor and nat-anchor "com.apple/*"; a pf.conf without one gets the guard's
// own at the top, since PF takes the first translation rule that matches (-N reloads only the translation rules, every filter rule and option stays).
func darwinEnsureTranslationHooks(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "/sbin/pfctl", "-s", "nat").Output()
	if err != nil {
		return fmt.Errorf("read the PF translation rules: %w", err)
	}
	missing := darwinMissingTranslationHooks(string(out), darwinAnchor)
	if missing == "" {
		return nil
	}
	_, err = darwinRun(ctx, missing+string(out), "/sbin/pfctl", "-N", "-f", "-")
	return err
}
