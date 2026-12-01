package inbox

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// OwnedFileName reports a file Paperboat itself keeps in the Inbox root, each by its exact generated name: the receipt
// journal, its lock, a set-aside unreadable journal, a partial transfer, a delivery's staging file, the writability
// probe, and atomicfile's crash-left temporary of the journal. pb uninstall removes an
// Inbox that holds only these (and OS clutter); anything else is the user's.
// A partial transfer is transferPartPrefix + its transfer ID + transferPartSuffix.
const (
	transferPartPrefix = ".paperboat-transfer-"
	transferPartSuffix = ".part"
)

func OwnedFileName(name string) bool {
	switch {
	case name == journalName, name == journalLockName:
		return true
	case strings.HasPrefix(name, transferPartPrefix) && strings.HasSuffix(name, transferPartSuffix):
		return protocol.ValidFileTransferID(strings.TrimSuffix(strings.TrimPrefix(name, transferPartPrefix), transferPartSuffix))
	case fullMatch(name, probePrefix, "0123456789", 0):
		return true
	case fullMatch(name, deliveryPrefix, "0123456789abcdef", 16):
		return true
	case fullMatch(name, journalName+rejectedInfix, "0123456789", 0):
		return true
	}
	return atomicfile.IsTemporaryFor(journalName, name)
}

// fullMatch reports name == prefix + a suffix made only of alphabet (exactly length characters, or one or more when
// length is 0): the exact generated format, so a user file such as ".paperboat-inbox-probe-notes" never matches.
func fullMatch(name, prefix, alphabet string, length int) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok || suffix == "" || (length > 0 && len(suffix) != length) {
		return false
	}
	for _, r := range suffix {
		if !strings.ContainsRune(alphabet, r) {
			return false
		}
	}
	return true
}
