package connectorprotocol

import (
	"fmt"
	"strings"
)

const (
	// MaxSharedFiles is the most Inbox files and folders one link leads to.
	MaxSharedFiles = 100
	// MaxOriginAddressBytes bounds every origin address but that of a "file" origin.
	MaxOriginAddressBytes = 512
	inboxFileIDBytes      = 16
)

// SharedFileIDs reads the address of a "file" origin: 1 to MaxSharedFiles different Inbox file ids (16 lowercase hex)
// joined by commas. The machine resolves each in its Inbox folder, so an address never names a path. Nil if it is not one.
func SharedFileIDs(address string) []string {
	if len(address) > MaxSharedFiles*(inboxFileIDBytes+1)-1 {
		return nil
	}
	ids, seen := strings.Split(address, ","), map[string]bool{}
	for _, id := range ids {
		if len(id) != inboxFileIDBytes || strings.Trim(id, "0123456789abcdef") != "" || seen[id] {
			return nil
		}
		seen[id] = true
	}
	return ids
}

// SharedTooLarge is the answer to more bytes than one link takes, in the words of the server, pb and the app; the
// console has the same sentence (console/lib/files.ts sharedTooLarge).
func SharedTooLarge(maxBytes int64) string {
	return fmt.Sprintf("Up to %d MB can be shared as one link. Send more with pb send.", maxBytes>>20)
}

// ValidOriginAddressSize bounds an origin address: a "file" origin's by its ids, any other to MaxOriginAddressBytes.
func ValidOriginAddressSize(scheme, address string) bool {
	if scheme == "file" {
		return SharedFileIDs(address) != nil
	}
	return address != "" && len(address) <= MaxOriginAddressBytes
}
