package tunnelcert

import "time"

// Test-only constructors for the in-memory fakes. The production
// constructors were removed as dead in non-test builds; these copies (from
// the pre-cleanup text) keep the live fake behaviour available to tests in
// this package only.
func newMemoryStore() *MemoryStore {
	return &MemoryStore{
		current: make(map[string]StoredCertificate), leafCurrent: make(map[string]StoredCertificate),
		previewCurrent: make(map[string]StoredCertificate), previewLeafCurrent: make(map[string]StoredCertificate),
		all: make(map[string]StoredCertificate), previewAuthorities: make(map[string]Domain),
	}
}

func newMemoryLock() *MemoryLock { return &MemoryLock{leases: make(map[string]memoryLease)} }

func newMemoryDistributor() *MemoryDistributor {
	return &MemoryDistributor{Targets: make(map[string]bool), Active: make(map[string]bool)}
}

func newMemoryDistributionActionStore() *MemoryDistributionActionStore {
	return &MemoryDistributionActionStore{actions: map[string]DistributionAction{}}
}

func newCloudflareAddressAdmission() *cloudflareAddressAdmission {
	return &cloudflareAddressAdmission{concurrent: make(chan struct{}, 2), tokens: cloudflareAddressBurst, updated: time.Now()}
}
