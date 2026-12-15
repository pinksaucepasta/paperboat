//go:build windows

package localdns

// Prior art: teleport lib/vnet/osconfig_windows.go (configureDNSAtNRPTKey, forceRefreshComputerPolicies) and
// tailscale net/dns/nrpt_windows.go (writeNRPTValues), net/dns/flush_windows.go (ipconfig /flushdns).

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	// The DNS Client service reads its Name Resolution Policy Table from the local key, unless the group policy key
	// exists: then the local rules are ignored and the rule has to be under the policy key too.
	nrptLocalBase  = `SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\DnsPolicyConfig`
	nrptPolicyBase = `SOFTWARE\Policies\Microsoft\Windows NT\DNSClient\DnsPolicyConfig`
	// nrptRuleID is Paperboat's one rule, generated once. The fixed key is the journal: Remove deletes exactly this
	// key, also after a crash, and never a rule of another program.
	nrptRuleID       = `{f953ba12-ea0a-45f1-bf2c-e040a211eb8e}`
	nrptLocalRule    = nrptLocalBase + `\` + nrptRuleID
	nrptPolicyRule   = nrptPolicyBase + `\` + nrptRuleID
	nrptGenericDNS   = 0x8 // ConfigOptions: only GenericDNSServers is set
	flushDNSDeadline = 10 * time.Second
	// refreshPolicyDeadline bounds a group policy refresh, which may wait on a domain controller.
	refreshPolicyDeadline = 30 * time.Second
)

// nrptRule is one NRPT entry: a ".suffix" sent to one DNS server.
type nrptRule struct{ suffix, server string }

// nrptRegistry is the part of HKLM the rule touches; tests use a fake.
type nrptRegistry interface {
	exists(path string) (bool, error)
	write(path string, rule nrptRule) error
	// remove deletes the key at path; a missing key is not an error.
	remove(path string) (existed bool, err error)
}

type nrptResolverConfig struct {
	registry      nrptRegistry
	refreshPolicy func(context.Context) error
	flushCache    func(context.Context) error
}

// NewResolverConfig sends DNS for one domain to the local DNS server through an NRPT rule. stateDir is not used: the
// rule's fixed registry key is its own journal.
func NewResolverConfig(string) ResolverConfig {
	return &nrptResolverConfig{registry: machineRegistry{}, refreshPolicy: refreshMachinePolicy, flushCache: flushDNSCache}
}

// Apply installs the rule. An error after a write (policy refresh, cache flush) may leave the rule in place; Remove
// clears it.
func (c *nrptResolverConfig) Apply(ctx context.Context, domain string, server netip.Addr) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clean, err := splitdns.NormalizeBrowserDomain(domain)
	if err != nil {
		return fmt.Errorf("configure Windows DNS for Services names: %w", err)
	}
	if server != machineloopback.LocalDNS.Addr() {
		// Only the guard may bind this address (WFP), so the domain never points at an address another user can take.
		return fmt.Errorf("configure Windows DNS for Services names: DNS server %v is not the guard's %v", server, machineloopback.LocalDNS.Addr())
	}
	rule := nrptRule{suffix: "." + clean, server: server.String()}
	policy, err := c.registry.exists(nrptPolicyBase)
	if err != nil {
		return fmt.Errorf("configure Windows DNS for Services names: read HKLM\\%s: %w", nrptPolicyBase, err)
	}
	paths := []string{nrptLocalRule}
	if policy {
		// shortcut: a group policy refresh drops this copy until the next Apply; Teleport re-checks every 10 s,
		// do the same if machines under group policy lose Services names.
		paths = append(paths, nrptPolicyRule)
	}
	for _, path := range paths {
		if err := c.registry.write(path, rule); err != nil {
			primary := fmt.Errorf("configure Windows DNS for Services names: write HKLM\\%s: %w; run `pb doctor`", path, err)
			return errors.Join(primary, c.Remove(ctx))
		}
	}
	if policy {
		// The DNS Client service picks up rules under the policy key only after a policy refresh.
		if err := c.refreshPolicy(ctx); err != nil {
			return fmt.Errorf("configure Windows DNS for Services names: refresh machine group policy: %w", err)
		}
	}
	return c.flushCache(ctx)
}

func (c *nrptResolverConfig) Remove(ctx context.Context) error {
	var errs []error
	local, err := c.registry.remove(nrptLocalRule)
	if err != nil {
		errs = append(errs, fmt.Errorf("remove the Windows DNS rule for Services names: delete HKLM\\%s: %w", nrptLocalRule, err))
	}
	policy, err := c.registry.remove(nrptPolicyRule)
	if err != nil {
		errs = append(errs, fmt.Errorf("remove the Windows DNS rule for Services names: delete HKLM\\%s: %w", nrptPolicyRule, err))
	}
	if policy {
		if err := c.refreshPolicy(ctx); err != nil {
			errs = append(errs, fmt.Errorf("remove the Windows DNS rule for Services names: refresh machine group policy: %w", err))
		}
	}
	if local || policy {
		errs = append(errs, c.flushCache(ctx))
	}
	return errors.Join(errs...)
}

type machineRegistry struct{}

func (machineRegistry) exists(path string) (bool, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, key.Close()
}

func (machineRegistry) write(path string, rule nrptRule) (resultErr error) {
	key, _, err := registry.CreateKey(registry.LOCAL_MACHINE, path, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, key.Close()) }()
	// The four values of an NRPT rule (MS-GPNRPT 2.2.2.1): version 1, the suffixes, the servers, which options are set.
	if err := key.SetDWordValue("Version", 1); err != nil {
		return err
	}
	if err := key.SetStringsValue("Name", []string{rule.suffix}); err != nil {
		return err
	}
	if err := key.SetStringValue("GenericDNSServers", rule.server); err != nil {
		return err
	}
	return key.SetDWordValue("ConfigOptions", nrptGenericDNS)
}

func (machineRegistry) remove(path string) (bool, error) {
	err := registry.DeleteKey(registry.LOCAL_MACHINE, path)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

var refreshPolicyEx = windows.NewLazySystemDLL("userenv.dll").NewProc("RefreshPolicyEx")

// refreshMachinePolicy reapplies computer policy (RefreshPolicyEx(TRUE, RP_FORCE)). The call is synchronous and can wait
// on a domain controller, so the caller stops waiting at its deadline (the call itself finishes in the background).
func refreshMachinePolicy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, refreshPolicyDeadline)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		ok, _, err := refreshPolicyEx.Call(1, 1)
		if ok != 0 {
			err = nil
		} else if errors.Is(err, windows.ERROR_SUCCESS) {
			err = errors.New("RefreshPolicyEx failed without an error code")
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// flushDNSCache drops cached answers (also negative ones) so names under the domain resolve by the new rule at once.
func flushDNSCache(ctx context.Context) error {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return fmt.Errorf("flush the Windows DNS cache: find the system directory: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, flushDNSDeadline)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(system, "ipconfig.exe"), "/flushdns")
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("flush the Windows DNS cache: ipconfig /flushdns: %w: %s", err, output)
	}
	return nil
}
