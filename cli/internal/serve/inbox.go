package serve

import (
	"crypto/sha256"
	"errors"
)

const maxInboxNameAttempts = 1000

var ErrInboxCollision = errors.New("no collision-free serve Inbox name available")

type InboxCopy struct {
	Path   string
	Size   int64
	SHA256 [sha256.Size]byte
}
