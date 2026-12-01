package protocol

import "strings"

// FileTransferChunkBytes bounds one independently verified upload commit (stored-file pulls).
const FileTransferChunkBytes = 1 << 20

// A native upload is one streamed PATCH per segment, with no acknowledgement inside it: the transport's flow
// control paces the sender, so throughput is not bounded by round-trip time. The receiver fsyncs and commits
// every checkpoint (a cut resumes from the last one) and the segment bounds how long an update waits for it.
const (
	FileTransferSegmentBytes    = 64 << 20
	FileTransferCheckpointBytes = 16 << 20
)

// FileTransferPagination describes one bounded page of authorized metadata.
// Payload bytes are never included in history discovery.
type FileTransferPagination struct {
	Limit      int  `json:"limit"`
	Offset     int  `json:"offset"`
	Total      int  `json:"total"`
	NextOffset *int `json:"next_offset"`
}

func ValidFileTransferHistoryFilters(query, state string) bool {
	if len(query) > 256 || strings.ContainsAny(query, "\x00\r\n") {
		return false
	}
	switch state {
	case "", "created", "uploading", "published", "pending", "delivered", "failed", "canceled", "expired":
		return true
	}
	return false
}

// Transfer ID formats, exactly as minted: hostd's file-transfer service names a transfer
// TransferIDPrefix + a random (version 4) UUID in canonical lowercase form, and pb send to this computer names a
// local delivery SelfTransferIDPrefix + 16 lowercase hex digits (inbox.FileID). TestTransferIDMatchesMinter pins
// both to their minters.
const (
	TransferIDPrefix     = "transfer_"
	SelfTransferIDPrefix = "self_"
)

// ValidFileTransferID reports whether id is exactly one of the minted transfer ID formats. A receiver builds
// file names from the ID, so anything else is refused.
func ValidFileTransferID(id string) bool {
	if rest, ok := strings.CutPrefix(id, SelfTransferIDPrefix); ok {
		return len(rest) == 16 && lowerHex(rest)
	}
	rest, ok := strings.CutPrefix(id, TransferIDPrefix)
	if !ok || len(rest) != 36 {
		return false
	}
	for _, at := range []int{8, 13, 18, 23} {
		if rest[at] != '-' {
			return false
		}
	}
	if rest[14] != '4' || !strings.ContainsRune("89ab", rune(rest[19])) {
		return false
	}
	return lowerHex(rest[:8] + rest[9:13] + rest[14:18] + rest[19:23] + rest[24:])
}

func lowerHex(value string) bool {
	for _, r := range value {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}
