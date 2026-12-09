package managedssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clockleeway"
)

const (
	// CASetTokenType is the JWT header typ of a signed CA set; CASetClaimType is its claims' typ.
	CASetTokenType = "paperboat-ssh-ca-set+jwt"
	CASetClaimType = "ssh_ca_set"
	// MaxCASetLifetime bounds exp-iat. exp only gates accepting a new set: a host keeps its last written one offline.
	MaxCASetLifetime = 7 * 24 * time.Hour
	// MaxCASetTokenBytes bounds a token read from anywhere. Revocations have no count cap (6475298dd3): the server
	// keeps a key ID only while its certificate is valid, so 16 MiB holds about 100k of them.
	MaxCASetTokenBytes = 16 << 20
	maxKeyIDBytes      = 128
)

// Verify's errors; callers branch on them with errors.Is.
var (
	ErrBadSignature  = errors.New("managed SSH CA set signature is not valid")
	ErrInvalidClaims = errors.New("managed SSH CA set is malformed")
	ErrWrongMachine  = errors.New("managed SSH CA set is for another machine")
	ErrExpired       = errors.New("managed SSH CA set is expired or not yet valid")
	ErrStale         = errors.New("managed SSH CA set is older than the one in force")
)

// CASetClaims is what the server signs for one machine: the user CA keys it trusts, the principal every certificate
// must carry and the key IDs it refuses. Version grows with every change of keys or revocations and never goes down,
// so a host refuses a replayed older set (TUF: a client never accepts older metadata).
type CASetClaims struct {
	Type              string   `json:"typ"`
	MachineID         string   `json:"machine_id"`
	MachineGeneration uint64   `json:"machine_generation"`
	Principal         string   `json:"principal"`
	Keys              []string `json:"keys"`
	RevokedKeyIDs     []string `json:"revoked_key_ids"`
	Version           uint64   `json:"version"`
	IssuedAt          int64    `json:"iat"`
	ExpiresAt         int64    `json:"exp"`
}

// KeyLookup resolves a JWKS key id to the server's public signing key (cli hostruntime auth.JWKSCache).
type KeyLookup interface {
	Lookup(ctx context.Context, keyID string) (ed25519.PublicKey, bool, error)
}

// VerifyOptions binds a set to the verifying machine and the newest version it already applied.
type VerifyOptions struct {
	MachineID         string
	MachineGeneration uint64
	MinVersion        uint64
	Now               time.Time
}

// Check validates the claims on their own: shape, bounds and the iat/exp window at now (clockleeway).
func (c CASetClaims) Check(now time.Time) error {
	if c.Type != CASetClaimType || c.MachineID == "" || c.MachineGeneration == 0 || c.Version == 0 ||
		c.Principal != "pb:"+c.MachineID || !ValidCAPrincipal(c.Principal) ||
		len(c.Keys) == 0 || len(c.Keys) > MaxUserCAs ||
		c.IssuedAt <= 0 || c.ExpiresAt <= c.IssuedAt || c.ExpiresAt-c.IssuedAt > int64(MaxCASetLifetime/time.Second) {
		return ErrInvalidClaims
	}
	seen := make(map[[32]byte]bool, len(c.Keys))
	for _, raw := range c.Keys {
		// Canonical lines only (as the server stores them): no comment or line break reaches authorized_keys.
		key, err := ParsePublicKey(raw, true)
		if err != nil || key.PublicKey != raw || seen[key.Fingerprint] {
			return ErrInvalidClaims
		}
		seen[key.Fingerprint] = true
	}
	for _, id := range c.RevokedKeyIDs {
		if !ValidRevokedKeyID(id) || !strings.HasSuffix(id, ":"+c.MachineID) {
			return ErrInvalidClaims
		}
	}
	if !clockleeway.Valid(now, time.Unix(c.IssuedAt, 0), time.Unix(c.ExpiresAt, 0)) {
		return ErrExpired
	}
	return nil
}

// Sign makes the compact EdDSA JWT of claims that pass Check at their own iat. keyID names key in the JWKS.
func Sign(keyID string, key ed25519.PrivateKey, claims CASetClaims) (string, error) {
	if keyID == "" || len(keyID) > maxKeyIDBytes || len(key) != ed25519.PrivateKeySize {
		return "", errors.New("managed SSH CA set signing key is invalid")
	}
	if err := claims.Check(time.Unix(claims.IssuedAt, 0)); err != nil {
		return "", err
	}
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "typ": CASetTokenType, "kid": keyID})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	token := unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(unsigned)))
	if len(token) > MaxCASetTokenBytes {
		return "", ErrInvalidClaims
	}
	return token, nil
}

// Verify checks token's signature against keys, then its claims, its binding to opts' machine and generation, and
// that its version is at least opts.MinVersion. A lookup error is returned as is, so callers can retry.
func Verify(ctx context.Context, token string, keys KeyLookup, opts VerifyOptions) (CASetClaims, error) {
	parts := strings.Split(token, ".")
	if keys == nil || len(token) > MaxCASetTokenBytes || len(parts) != 3 {
		return CASetClaims{}, ErrInvalidClaims
	}
	header, e1 := decodeSegment(parts[0])
	body, e2 := decodeSegment(parts[1])
	signature, e3 := decodeSegment(parts[2])
	var h struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid"`
	}
	if e1 != nil || e2 != nil || e3 != nil || len(header) > 1024 || decodeExact(header, &h) != nil ||
		h.Algorithm != "EdDSA" || h.Type != CASetTokenType || h.KeyID == "" || len(h.KeyID) > maxKeyIDBytes {
		return CASetClaims{}, ErrInvalidClaims
	}
	public, found, err := keys.Lookup(ctx, h.KeyID)
	if err != nil {
		return CASetClaims{}, err
	}
	if !found || len(public) != ed25519.PublicKeySize || !ed25519.Verify(public, []byte(parts[0]+"."+parts[1]), signature) {
		return CASetClaims{}, ErrBadSignature
	}
	var claims CASetClaims
	if decodeExact(body, &claims) != nil {
		return CASetClaims{}, ErrInvalidClaims
	}
	if err := claims.Check(opts.Now); err != nil {
		return CASetClaims{}, err
	}
	if claims.MachineID != opts.MachineID || claims.MachineGeneration != opts.MachineGeneration {
		return CASetClaims{}, ErrWrongMachine
	}
	if claims.Version < opts.MinVersion {
		return CASetClaims{}, ErrStale
	}
	return claims, nil
}

func decodeSegment(value string) ([]byte, error) {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || base64.RawURLEncoding.EncodeToString(decoded) != value {
		return nil, ErrInvalidClaims
	}
	return decoded, nil
}

// decodeExact refuses unknown fields: signed claims stay exact, an unknown one could be a restriction (AGENTS.md).
func decodeExact(raw []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return ErrInvalidClaims
	}
	return nil
}
