package peeridentity

import (
	"crypto/ed25519"
	"encoding/binary"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
)

// signedFixture builds one canonical signed endpoint certificate the way
// shared/peeridentity's own certificate test does (PBEC payload + signature);
// wire.Sign was deleted as dead production code, so the fixture encodes it.
func signedFixture(t *testing.T, private ed25519.PrivateKey, account string, role wire.Role, endpoint string, generation, serial uint64, issued, expires time.Time) []byte {
	t.Helper()
	quic := [32]byte{2}
	payload := []byte{'P', 'B', 'E', 'C', wire.ProtocolVersion}
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(account)))
	payload = append(payload, account...)
	payload = append(payload, byte(role))
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(endpoint)))
	payload = append(payload, endpoint...)
	payload = append(payload, quic[:]...)
	payload = binary.BigEndian.AppendUint64(payload, generation)
	payload = binary.BigEndian.AppendUint64(payload, serial)
	payload = binary.BigEndian.AppendUint64(payload, uint64(issued.Unix()))
	payload = binary.BigEndian.AppendUint64(payload, uint64(expires.Unix()))
	return append(payload, ed25519.Sign(private, payload)...)
}
