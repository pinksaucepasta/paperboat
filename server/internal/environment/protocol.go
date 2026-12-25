package environment

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/base64url"

	"github.com/fxamacker/cbor/v2"
)

const MaxBrowserInteger = uint64(9007199254740991)

var (
	ErrProtocolInvalid   = errors.New("environment E2EE document is invalid")
	ErrProtocolSignature = errors.New("environment E2EE signature is invalid")
	identifierExpression = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

	canonicalEncoding cbor.EncMode
	strictDecoding    cbor.DecMode
)

func init() {
	var err error
	canonicalEncoding, err = cbor.CoreDetEncOptions().EncMode()
	if err != nil {
		panic(err)
	}
	strictDecoding, err = (cbor.DecOptions{
		DupMapKey:        cbor.DupMapKeyEnforcedAPF,
		IndefLength:      cbor.IndefLengthForbidden,
		TagsMd:           cbor.TagsAllowed,
		MaxNestedLevels:  16,
		MaxArrayElements: 2048,
		MaxMapPairs:      16,
		UTF8:             cbor.UTF8RejectInvalid,
	}).DecMode()
	if err != nil {
		panic(err)
	}
}

func EncodeCanonical(value any) ([]byte, error) { return canonicalEncoding.Marshal(value) }

func DecodeCanonicalBase64URL(value string, max int) ([]byte, error) {
	if value == "" || strings.Contains(value, "=") || len(value) > (max*4/3)+4 {
		return nil, ErrProtocolInvalid
	}
	raw, err := base64url.Decode(value)
	if err != nil || len(raw) == 0 || len(raw) > max || base64.RawURLEncoding.EncodeToString(raw) != value {
		return nil, ErrProtocolInvalid
	}
	return raw, nil
}

func DocumentID(raw []byte) string {
	digest := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(digest[:])
}

func canonical(raw []byte) bool {
	var value any
	if strictDecoding.Unmarshal(raw, &value) != nil {
		return false
	}
	encoded, err := canonicalEncoding.Marshal(value)
	return err == nil && bytes.Equal(encoded, raw)
}
func validCounter(value uint64) bool { return value > 0 && value <= MaxBrowserInteger }
func validIdentifier(value string) bool {
	return len(value) > 0 && len(value) <= 128 && identifierExpression.MatchString(value)
}
func digestText(value []byte) string { return "sha256:" + hex.EncodeToString(value) }
