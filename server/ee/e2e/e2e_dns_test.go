package e2e

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// e2eDNSCompany keeps address records in memory in place of a DNS company, and answers lookups from them.
type e2eDNSCompany struct {
	mu      sync.Mutex
	made    int
	records []tunnelcert.AddressRecord
}

func (c *e2eDNSCompany) ListAddressRecords(_ context.Context, hostname, _ string) (found []tunnelcert.AddressRecord, _ error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, record := range c.records {
		if record.Hostname == hostname {
			found = append(found, record)
		}
	}
	return found, nil
}

func (c *e2eDNSCompany) CreateAddressRecord(_ context.Context, record tunnelcert.AddressRecord, _ bool) (tunnelcert.AddressRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.made++
	record.ProviderID = fmt.Sprintf("record_%d", c.made)
	c.records = append(c.records, record)
	return record, nil
}

func (c *e2eDNSCompany) DeleteAddressRecord(_ context.Context, record tunnelcert.AddressRecord) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = slices.DeleteFunc(c.records, func(r tunnelcert.AddressRecord) bool { return r.ProviderID == record.ProviderID })
	return nil
}

func (c *e2eDNSCompany) LookupHost(ctx context.Context, hostname string) (addresses []string, _ error) {
	records, _ := c.ListAddressRecords(ctx, hostname, "")
	for _, record := range records {
		addresses = append(addresses, record.Address)
	}
	if len(addresses) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: hostname, IsNotFound: true}
	}
	return addresses, nil
}

// publishE2ENames publishes the names of regions and workspaces as a server with a DNS company's key does, until stop: this one has no
// key, so its own worker is off. Everything but the company is the real code.
func publishE2ENames(t *testing.T, database *db.DB, cfg config.Config) (stop func()) {
	company := &e2eDNSCompany{}
	publisher, err := tunnelcert.NewAddressReconciler(database, company, company)
	if err != nil {
		t.Fatal(err)
	}
	names := &selfhost.NodeNames{DB: database, Publisher: publisher, Domain: "nodes.example.test", TunnelBaseDomain: cfg.Tunnel.BaseDomain}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			if err := names.Sync(ctx); err != nil && ctx.Err() == nil {
				t.Logf("publish names: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}
