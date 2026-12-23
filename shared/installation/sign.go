package installation

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

// Every request from a machine of the installation (installation_machines) is signed with the key it joined with. The
// signed text is these lines: signatureVersion, the machine's id, the method, the path with its query, the time, and
// the SHA-256 of the body in hex.
//
// A request repeated within MaxClockDifference is accepted again: nothing keeps used signatures. What a machine sends
// must therefore do no harm the second time; a report only replaces an older one.
const (
	MachineHeader   = "Paperboat-Machine"
	TimeHeader      = "Paperboat-Time" // Unix seconds
	SignatureHeader = "Paperboat-Signature"

	MaxClockDifference = 5 * time.Minute
	MaxSignedBody      = 1 << 20

	signatureVersion = "paperboat-installation-v1"
	maxMachineID     = 128
)

var (
	// ErrSignature is the one answer for an unknown machine, a wrong signature and headers that are missing, given twice
	// or malformed.
	ErrSignature = errors.New("the request is not signed by a machine of this installation")
	// ErrClock is a request that the machine did sign, with a clock more than MaxClockDifference off.
	ErrClock = errors.New("the machine's clock is more than five minutes off")
	// ErrBodyTooLarge is a body over MaxSignedBody.
	ErrBodyTooLarge = errors.New("the request body is too large")
)

// Sign signs req, which carries body, as machineID.
func Sign(req *http.Request, machineID string, key ed25519.PrivateKey, body []byte) {
	signAt(req, machineID, key, body, time.Now())
}

func signAt(req *http.Request, machineID string, key ed25519.PrivateKey, body []byte, now time.Time) {
	sent := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set(MachineHeader, machineID)
	req.Header.Set(TimeHeader, sent)
	req.Header.Set(SignatureHeader, base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, signedText(req, machineID, sent, body))))
}

// MachineID is the machine req says it comes from, for looking up its key; only Verify proves it.
func MachineID(req *http.Request) (string, error) {
	id, ok := single(req.Header, MachineHeader)
	if !ok || len(id) > maxMachineID {
		return "", ErrSignature
	}
	return id, nil
}

// Verify checks that the holder of publicKey signed req with body. publicKey is nil for a machine nobody knows. Read the
// body with a limit of MaxSignedBody+1 bytes, so that a larger one is refused here and never read whole.
func Verify(req *http.Request, body []byte, publicKey ed25519.PublicKey, now time.Time) error {
	if len(body) > MaxSignedBody {
		return ErrBodyTooLarge
	}
	id, err := MachineID(req)
	if err != nil {
		return err
	}
	sent, timeOK := single(req.Header, TimeHeader)
	encoded, signatureOK := single(req.Header, SignatureHeader)
	seconds, err := strconv.ParseInt(sent, 10, 64)
	if !timeOK || !signatureOK || err != nil || seconds < 0 || strconv.FormatInt(seconds, 10) != sent {
		return ErrSignature
	}
	signature, err := base64url.Decode(encoded)
	if err != nil || len(publicKey) != ed25519.PublicKeySize || !ed25519.Verify(publicKey, signedText(req, id, sent, body), signature) {
		return ErrSignature
	}
	// Only now: whoever cannot sign learns nothing about the time either.
	if off := now.Unix() - seconds; off > int64(MaxClockDifference/time.Second) || off < -int64(MaxClockDifference/time.Second) {
		return ErrClock
	}
	return nil
}

func signedText(req *http.Request, machineID, sent string, body []byte) []byte {
	method := req.Method
	if method == "" {
		method = http.MethodGet // what an empty one means to net/http
	}
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{signatureVersion, machineID, method, req.URL.RequestURI(), sent, hex.EncodeToString(sum[:])}, "\n"))
}

// single is a header given exactly once and not empty.
func single(header http.Header, name string) (string, bool) {
	values := header.Values(name)
	if len(values) != 1 || values[0] == "" {
		return "", false
	}
	return values[0], true
}

// IDOf is the id of the machine that holds key.
func IDOf(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	return "machine_" + hex.EncodeToString(sum[:16])
}
