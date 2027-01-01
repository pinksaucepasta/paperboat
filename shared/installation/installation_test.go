package installation

import "testing"

func TestPbhReadsItsOwnNames(t *testing.T) {
	for name, want := range map[string]bool{
		DNSProvider: true, "PAPERBOAT_DNS_API_TOKEN": true, "PAPERBOAT_BACKUP_TO_BUCKET": true, "PAPERBOAT_BACKUP_ALSO_TO_HOST": true,
		"PAPERBOAT_STORAGE_ENDPOINT": false, DNSPrefix: false, "PAPERBOAT_TYPO": false, "PAPERBOAT_BACKUP_TYPO": false,
	} {
		if PbhReads(name) != want {
			t.Errorf("PbhReads(%s) = %v", name, !want)
		}
	}
}
