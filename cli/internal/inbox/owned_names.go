package inbox

import (
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// A partial transfer is transferPartPrefix + its transfer ID + transferPartSuffix.
const (
	transferPartPrefix = ".paperboat-transfer-"
	transferPartSuffix = ".part"
	// transferLockSuffix ends the name of the lock a delivery holds beside its partial transfer.
	transferLockSuffix = ".lock"
	// unpackPrefix + a transfer ID is the hidden folder a received folder is unpacked into before it is renamed into place.
	unpackPrefix = ".paperboat-unpack-"
	// publishSuffix ends "." + transfer ID + publishSuffix, what the file-transfer service moves into the Inbox before
	// it gives it its name (hostruntime/filetransfer/publication.go).
	publishSuffix = ".publish"
	// phoneNotes is the Android app's notes on what it saved out of its Inbox: phoneNotes + ".json", or + "-" + 16 hex
	// + ".json" for a saved folder, each with AtomicFile's ".new" or ".bak" beside it (SavedFiles.kt).
	phoneNotes = ".paperboat-saved"
)

// SelfFolderPrefix + 16 hex is the hidden folder `pb send` to this computer unpacks a folder into.
const SelfFolderPrefix = ".pb-folder-"

func unpackFolderName(name string) bool {
	id, ok := strings.CutPrefix(name, unpackPrefix)
	return ok && protocol.ValidFileTransferID(id)
}

func publishName(name string) bool {
	id, hidden := strings.CutPrefix(name, ".")
	id, suffixed := strings.CutSuffix(id, publishSuffix)
	return hidden && suffixed && protocol.ValidFileTransferID(id)
}

// stagingFolderName reports a folder a delivery builds in the Inbox before it has its name.
func stagingFolderName(name string) bool {
	return unpackFolderName(name) || publishName(name) || fullMatch(name, SelfFolderPrefix, "0123456789abcdef", 16)
}

func phoneNotesName(name string) bool {
	rest, ok := strings.CutPrefix(name, phoneNotes)
	if !ok {
		return false
	}
	if saved, found := strings.CutSuffix(rest, ".new"); found {
		rest = saved
	} else {
		rest = strings.TrimSuffix(rest, ".bak")
	}
	key, ok := strings.CutSuffix(rest, ".json")
	return ok && (key == "" || fullMatch(key, "-", "0123456789abcdef", 16))
}

// OwnedFileName reports a name Paperboat itself puts into an Inbox's top folder, each by its exact generated form: the
// receipt journal, its lock and a set-aside unreadable journal, the share link paths and their lock, the key of the
// file ids, atomicfile's crash-left temporaries of the three, a partial transfer and its lock, a delivery's staging file or folder, the writability probe and
// the phone's notes. Windows and macOS file systems ignore case, so there every case of such a name is that name.
// Only these, and only in the top folder, are special: they are not listed, pb uninstall removes an Inbox that holds
// nothing else, and a received item of such a name is stored under the next numbered one. Everything else, hidden or
// not, is the user's.
func OwnedFileName(name string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		name = strings.ToLower(strings.ToUpper(name)) // by way of upper case: "ſ" is an "s" to these file systems
	}
	switch {
	case name == journalName, name == journalLockName, name == linksName, name == linksLockName, name == idKeyName:
		return true
	case strings.HasPrefix(name, transferPartPrefix):
		id := strings.TrimPrefix(name, transferPartPrefix)
		id, part := strings.CutSuffix(id, transferPartSuffix)
		id, lock := strings.CutSuffix(id, transferLockSuffix)
		return part != lock && protocol.ValidFileTransferID(id)
	case fullMatch(name, probePrefix, "0123456789", 0):
		return true
	case fullMatch(name, deliveryPrefix, "0123456789abcdef", 16):
		return true
	case fullMatch(name, journalName+rejectedInfix, "0123456789", 0):
		return true
	case stagingFolderName(name), phoneNotesName(name):
		return true
	}
	return atomicfile.IsTemporaryFor(journalName, name) || atomicfile.IsTemporaryFor(linksName, name) || atomicfile.IsTemporaryFor(idKeyName, name)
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
