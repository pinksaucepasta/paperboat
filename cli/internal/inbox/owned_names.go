package inbox

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// OwnedFileName reports a file Paperboat itself keeps in the Inbox root: the receipt journal, its lock, a partial
// transfer, the writability probe, and atomicfile's crash-left temporary of the journal. pb uninstall removes an
// Inbox that holds only these (and OS clutter); anything else is the user's.
func OwnedFileName(name string) bool {
	switch {
	case name == journalName, name == journalLockName:
		return true
	case strings.HasPrefix(name, ".paperboat-transfer-") && strings.HasSuffix(name, ".part"):
		return true
	case strings.HasPrefix(name, ".paperboat-inbox-probe-"):
		return true
	}
	return atomicfile.IsTemporaryFor(journalName, name)
}
