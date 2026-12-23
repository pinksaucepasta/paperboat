package installation

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

// A name belongs to pbh or to the server, never to both: pbh would keep a setting the server waits for.
func TestPbhAndTheServerShareNoName(t *testing.T) {
	for _, list := range [][]string{serverenv.Settable, serverenv.Secrets, serverenv.Owned} {
		for _, name := range list {
			if PbhReads(name) {
				t.Errorf("%s is a setting of the server and of pbh", name)
			}
		}
	}
	for name, want := range map[string]bool{
		DNSProvider: true, "PAPERBOAT_DNS_API_TOKEN": true, "PAPERBOAT_BACKUP_TO_BUCKET": true, "PAPERBOAT_BACKUP_ALSO_TO_HOST": true,
		"PAPERBOAT_STORAGE_ENDPOINT": true, DNSPrefix: false, "PAPERBOAT_TYPO": false, "PAPERBOAT_BACKUP_TYPO": false,
	} {
		if PbhReads(name) != want {
			t.Errorf("PbhReads(%s) = %v", name, !want)
		}
	}
}
