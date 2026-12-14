package httpapi

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is defined over HMAC-SHA1.
	"encoding/base32"
	"encoding/binary"
	"strconv"
	"strings"
	"time"
)

// totpCodeForTest is the authenticator-side TOTP for a base32 secret at a moment, copied from the
// deleted operatorauth.TOTPCode (which wrapped the live totpAt). Tests act as the authenticator.
func totpCodeForTest(secretBase32 string, at time.Time) (string, error) {
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimSpace(secretBase32)))
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha1.New, secret)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(at.Unix()/30))
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff) % 1_000_000
	code := strconv.FormatUint(uint64(value), 10)
	return strings.Repeat("0", max(0, 6-len(code))) + code, nil
}
