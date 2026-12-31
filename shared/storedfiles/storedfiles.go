// Package storedfiles defines encrypted, accept-first team bucket deliveries, and the sealed file list that every send
// to a teammate, stored or live, gives the server.
package storedfiles

import (
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
	"time"
)

const (
	Lifetime         = 30 * 24 * time.Hour
	MaxParts         = 65536
	MaxRecipients    = 128
	MaxMetadataBytes = 16 << 20
	// MaxSealedManifestBytes bounds the sealed file list: the plaintext bound plus key commitment, nonce and tag.
	MaxSealedManifestBytes = 16384 + SealedManifestOverhead
	SealedManifestOverhead = 32 + 12 + 16
	MaxFiles               = 10
	// MaxSealedKeyBytes bounds a signed key sealed to one machine or account (cli/internal/environmente2ee stored_file.go):
	// its claims name the recipient's public key, two ids and a digest.
	MaxSealedKeyBytes = 640 + hybridkem.PublicKeySize + hybridkem.Overhead + 32
	MachinePath       = "/v1/machine/stored-transfers"
)

// File is one entry of the sealed manifest. Only the sender, the recipient and
// their machines see it; the server stores SealedManifest, never a File.
type File struct {
	Basename string `json:"basename"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	// Directory says the bytes are the tar of a folder, which the receiver unpacks into a folder named Basename.
	Directory bool `json:"directory,omitempty"`
}

// Declared reports whether files are the number of files and the total size the sender told the server.
func Declared(files []File, count int, total int64) bool {
	for _, file := range files {
		if file.Size < 0 || file.Size > total {
			return false
		}
		total -= file.Size
	}
	return len(files) == count && total == 0
}

type Part struct {
	Index  int    `json:"index"`
	File   int    `json:"file"`
	Offset int64  `json:"offset"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type Recipient struct {
	MachineID  string `json:"machine_id"`
	HostPublic []byte `json:"host_public"`
}
type Metadata struct {
	Parts        []Part            `json:"parts"`
	SealedKeys   map[string][]byte `json:"sealed_keys"`
	WriterPublic []byte            `json:"writer_public"`
}
type Delivery struct {
	SourceMachineID string `json:"source_machine_id"`
	SenderAccount   string `json:"sender_account"`
	// SenderName and SourceMachineName are what the Inbox says about where the files came from.
	SenderName        string `json:"sender_name"`
	SourceMachineName string `json:"source_machine_name"`
	// Held: the sealed parts come from the machine that kept them, not from a bucket.
	Held           bool   `json:"held,omitempty"`
	RequestID      string `json:"request_id"`
	ManifestDigest string `json:"manifest_digest"`
	SealedManifest []byte `json:"sealed_manifest"`
	// FileCount and TotalBytes are the request row's: the opened manifest must match both.
	FileCount  int      `json:"file_count"`
	TotalBytes int64    `json:"total_bytes"`
	Metadata   Metadata `json:"metadata"`
}
type Page struct {
	Transfers []Delivery `json:"transfers"`
}
type Range struct {
	First int `json:"first"`
	Count int `json:"count"`
}
type URLs struct {
	URLs []teambucket.Authority `json:"urls"`
}

func PartKey(prefix, id string, index int) (string, error) {
	// Reuse the bucket's validated ID and index layout; only the namespace differs.
	key, err := teambucket.RecordingSegmentKey("", id, index)
	if err != nil {
		return "", err
	}
	_ = key
	if prefix != "" {
		prefix += "/"
	}
	return fmt.Sprintf("%sv1/files/%s/%06d.part", prefix, id, index), nil
}
