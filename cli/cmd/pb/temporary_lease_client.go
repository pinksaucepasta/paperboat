package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// temporaryDomainLeaseClient adds requested aliases to the canonical lease
// create payload and carries the server's projected public URL through the
// temporary tunnel session. The server owns alias IDs, readiness, and endpoint changes.
type temporaryDomainLeaseClient struct {
	*tunnellease.APILeaseClient
	client  *api.Client
	domains []string

	permanent atomic.Bool // the tunnel was made lasting

	askedPermanent bool // becameTunnel asked the server (the command's own goroutine only)
}

// errTunnelMadePermanent ends the watch of a temporary tunnel that became a lasting one; endPermanentTunnel turns it into a clean end.
var errTunnelMadePermanent = errors.New("the temporary tunnel was made permanent")

func (c *temporaryDomainLeaseClient) Create(ctx context.Context, request tunnellease.LeaseRequest) (tunnellease.Lease, error) {
	if c == nil || c.client == nil {
		return tunnellease.Lease{}, errors.New("temporary tunnel domain lease client is unavailable")
	}
	return c.CreateWithDomains(ctx, request, c.domains)
}

func (c *temporaryDomainLeaseClient) Get(ctx context.Context, tunnelID string) (tunnellease.Lease, error) {
	if c == nil || c.client == nil {
		return tunnellease.Lease{}, errors.New("temporary tunnel domain lease client is unavailable")
	}
	lease, err := c.APILeaseClient.Get(ctx, tunnelID)
	if errors.Is(err, tunnelv1.ErrNotLeased) {
		c.permanent.Store(true)
		return tunnellease.Lease{}, errTunnelMadePermanent
	}
	return lease, err
}

// WaitMachineEvents lets the foreground observer wait for the temporary tunnel's owner machine topics instead
// of polling the lease.
func (c *temporaryDomainLeaseClient) WaitMachineEvents(ctx context.Context, machineID string, known map[string]int64) (map[string]int64, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("temporary tunnel domain lease client is unavailable")
	}
	return c.client.WaitMachineEvents(ctx, machineID, known)
}

var _ tunnellease.LeaseChangeWaiter = (*temporaryDomainLeaseClient)(nil)

func observeTemporaryDomainChanges(ctx context.Context, client *api.Client, tunnelID string, requested []string, observe func(api.TunnelDomain) error) error {
	if ctx == nil || client == nil || observe == nil {
		return errors.New("temporary tunnel domain observer is not configured")
	}
	if len(requested) == 0 {
		return nil
	}
	requested, err := api.NormalizeLeaseDomains(requested)
	if err != nil {
		return err
	}
	seen := make(map[string]string, len(requested))
	hadFailure := false
	reportedFailure := false
	var failureContext context.Context
	// Domain progress does not move an event topic, so a domain that waits on the user's DNS backs off
	// to one read per temporaryDomainPollMax; any observed change reads at the fast interval again.
	delay := temporaryDomainPollMin
	for {
		changed := false
		lease, err := client.GetTunnelLease(ctx, tunnelID)
		if errors.Is(err, tunnelv1.ErrNotLeased) {
			return nil // made permanent meanwhile: its domains go on without this command
		}
		if err == nil {
			if hadFailure {
				if reporter := errorreport.Current(); reporter != nil {
					reporter.Observe(failureContext, "paperboat-cli", "tunnel", "success", 0)
				}
				if recorder := diagnostics.FromContext(failureContext); recorder != nil {
					_ = recorder.RecordWithSupportReference("tunnel", "recovered", "info", supportref.FromContext(failureContext), map[string]string{
						"component": "paperboat-cli",
						"operation": "tunnel",
					})
				}
			}
			hadFailure = false
			reportedFailure = false
			failureContext = nil
			terminal := true
			ready := true
			for _, hostname := range requested {
				domain, ok := temporaryDomainByHostname(lease.Domains, hostname)
				if !ok {
					terminal = false
					ready = false
					continue
				}
				key := temporaryDomainObservationKey(domain)
				if seen[hostname] != key {
					seen[hostname] = key
					changed = true
					if err := observe(domain); err != nil {
						return temporaryFailure("temporary tunnel domain status output failed", err)
					}
				}
				if temporaryDomainReady(domain) {
					continue
				}
				ready = false
				switch domain.State {
				case "released", "expired", "conflict", "dns_error", "tls_error", "quarantined":
				default:
					terminal = false
				}
			}
			if ready || terminal {
				return nil
			}
		} else {
			fault := errorreport.ProjectFault(ctx, "paperboat-cli", "tunnel", "command", "command_failed", err)
			if fault.Outcome != "canceled" {
				hadFailure = true
				if failureContext == nil {
					failureContext = supportref.WithContext(ctx, fault.SupportReference)
				}
				if !reportedFailure && !errorreport.HTTPAttemptObserved(err) {
					errorreport.Current().ObserveFailure(failureContext, "paperboat-cli", "tunnel", "command", "command_failed", err)
					reportedFailure = true
				}
			}
		}
		if changed {
			delay = temporaryDomainPollMin
		}
		timer := time.NewTimer(delay)
		delay = min(delay*2, temporaryDomainPollMax)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil
		}
	}
}

const (
	temporaryDomainPollMin = 500 * time.Millisecond
	temporaryDomainPollMax = 15 * time.Second
)

func temporaryDomainByHostname(domains []api.TunnelDomain, hostname string) (api.TunnelDomain, bool) {
	for _, domain := range domains {
		if domain.Hostname == hostname {
			return domain, true
		}
	}
	return api.TunnelDomain{}, false
}

func temporaryDomainReady(domain api.TunnelDomain) bool {
	return domain.State == "ready" // a certificate still serving is ready, whatever became of its renewal
}

func temporaryDomainObservationKey(domain api.TunnelDomain) string {
	data, _ := json.Marshal(struct {
		State       string                     `json:"state"`
		DNS         tunnelv1.DomainDNS         `json:"dns"`
		Certificate tunnelv1.DomainCertificate `json:"certificate"`
	}{domain.State, domain.DNS, domain.Certificate})
	return string(data)
}

func writeTemporaryDomainJSON(writer io.Writer, tunnelID string, domain api.TunnelDomain) error {
	return writeCLIJSON(writer, struct {
		Event    string           `json:"event"`
		TunnelID string           `json:"tunnel_id"`
		Domain   api.TunnelDomain `json:"domain"`
	}{"domain_status", tunnelID, domain})
}

func writeTemporaryDomainStatus(writer io.Writer, domain api.TunnelDomain) error {
	_, err := fmt.Fprintf(writer, "Domain %s: state=%s certificate=%s\n", domain.Hostname, domain.State, tunnelCertificateText(domain))
	return err
}
