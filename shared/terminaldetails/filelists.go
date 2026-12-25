package terminaldetails

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// The same grant and channel read the file names of a live send to a teammate. The server holds the list sealed; the
// machine it goes to, and the one it comes from, hold the keys that open it. The files a machine keeps for a phone have no
// list at the server: that machine names them from what it keeps.

const (
	// ScopeFiles opens the sealed file lists the grant names, and nothing else.
	ScopeFiles = "inbox:names"
	// MaxListsBytes bounds the lists of one request, so it fits a control frame; one list always does.
	MaxListsBytes = 32 << 10
)

// SealedList is one request's file list as the server holds it, with its key sealed to the asked machine; or, with
// PhoneID, the delivery RequestID the asked machine keeps for that phone.
type SealedList struct {
	RequestID      string `json:"request_id"`
	PhoneID        string `json:"phone_id,omitempty"`
	ManifestDigest string `json:"manifest_digest,omitempty"`
	SealedManifest []byte `json:"sealed_manifest,omitempty"`
	SealedKey      []byte `json:"sealed_key,omitempty"`
	WriterPublic   []byte `json:"writer_public,omitempty"`
}

// FileList is an opened list.
type FileList struct {
	RequestID string             `json:"request_id"`
	Files     []storedfiles.File `json:"files"`
}

// ListsHash is the request hash of a grant for lists.
func ListsHash(lists []SealedList) string {
	encoded, _ := json.Marshal(lists) // strings and bytes always encode, and unambiguously
	sum := sha256.Sum256(append([]byte("file-lists\x00"), encoded...))
	return hex.EncodeToString(sum[:])
}

// NamesLists reports whether lists may be opened with a grant of this request hash.
func NamesLists(requestHash string, lists []SealedList) bool {
	return len(lists) > 0 && len(lists) <= MaxSessions && requestHash == ListsHash(lists)
}

// FilesOf is the opened lists of the asked requests, their names free of control and direction characters.
func (a Answer) FilesOf(lists []SealedList) map[string][]storedfiles.File {
	out := make(map[string][]storedfiles.File, len(lists))
	for _, one := range a.Lists {
		if len(one.Files) == 0 || !slices.ContainsFunc(lists, func(asked SealedList) bool { return asked.RequestID == one.RequestID }) {
			continue
		}
		for i := range one.Files {
			one.Files[i].Basename = Text(one.Files[i].Basename, 255)
		}
		out[one.RequestID] = one.Files
	}
	return out
}
