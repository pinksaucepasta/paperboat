package quicforward

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"

	"github.com/quic-go/quic-go"
)

const (
	idSize   = aes.BlockSize
	markSize = 8
)

type mark [markSize]byte

// IDs makes the connection IDs of one channel's connections: an encrypted block of the channel's mark and random bytes. Only the
// edges can read the mark, so a client that moves to another address cannot be followed by its IDs (RFC 9000 5.1). It is the
// one-pass encryption of the IETF's QUIC-LB draft, with the mark in the place of the server ID.
type IDs struct {
	block cipher.Block
	mark  mark
}

var _ quic.ConnectionIDGenerator = IDs{}

// NewIDs takes what the forwarding edge sent: its key (aes.BlockSize bytes) and the channel's mark.
func NewIDs(key, m []byte) (IDs, error) {
	block, err := aes.NewCipher(key)
	if err != nil || len(m) != markSize {
		return IDs{}, errBadIDs
	}
	return IDs{block: block, mark: mark(m)}, nil
}

func (g IDs) GenerateConnectionID() (quic.ConnectionID, error) {
	var id [idSize]byte
	copy(id[:], g.mark[:])
	if _, err := rand.Read(id[markSize:]); err != nil {
		return quic.ConnectionID{}, err
	}
	g.block.Encrypt(id[:], id[:])
	return quic.ConnectionIDFromBytes(id[:]), nil
}

func (IDs) ConnectionIDLen() int { return idSize }

// markOf reads the mark of a connection ID; one that this process did not have made gives random bytes.
func markOf(block cipher.Block, id []byte) mark {
	var plain [idSize]byte
	block.Decrypt(plain[:], id)
	return mark(plain[:markSize])
}
