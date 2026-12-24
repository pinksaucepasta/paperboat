package credentials

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is defined over HMAC-SHA1, which every authenticator app implements.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RFC 6238 TOTP: 30 s steps, 6 digits, one step of clock skew either way, a code usable once. Prior art: teleport
// lib/auth/password.go checkOTP (ValidateCustom with Period/Skew/Digits and a used-token record that rejects replays) and
// lib/auth/accountrecovery.go (recovery codes as the way back in).
const (
	TOTPPeriod        = 30
	totpSkew          = 1
	RecoveryCodeCount = 10
	totpIssuer        = "Paperboat"
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// totpAt is the RFC 4226 truncation of HMAC-SHA1(secret, step) as six digits.
func totpAt(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff) % 1_000_000
	digits := strconv.FormatUint(uint64(value), 10)
	return strings.Repeat("0", max(0, 6-len(digits))) + digits
}

// matchTOTP returns the time step the code proves, or 0. A step at or before lastUsed is a replay and is refused.
func matchTOTP(secret []byte, code string, now time.Time, lastUsed int64) int64 {
	if len(code) != 6 {
		return 0
	}
	current := now.Unix() / TOTPPeriod
	var matched int64
	for step := current - totpSkew; step <= current+totpSkew; step++ {
		// Every step is compared, so timing does not reveal which one matched.
		if subtle.ConstantTimeCompare([]byte(totpAt(secret, step)), []byte(code)) == 1 && step > lastUsed {
			matched = step
		}
	}
	return matched
}

// NormalizeCode is a code as people type it, without spaces and dashes.
func NormalizeCode(code string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
}

// IsTOTPCode tells six digits from a recovery code.
func IsTOTPCode(code string) bool {
	return len(code) == 6 && strings.Trim(code, "0123456789") == ""
}

// newRecoveryCode is 80 random bits, shown as xxxx-xxxx-xxxx-xxxx.
func newRecoveryCode() string {
	raw := make([]byte, 10)
	_, _ = rand.Read(raw) // never fails
	s := strings.ToLower(base32NoPad.EncodeToString(raw))
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

// TOTPURI is what the QR code of an authenticator setup carries.
func TOTPURI(email, encoded string) string {
	return "otpauth://totp/" + url.PathEscape(totpIssuer+":"+email) + "?secret=" + encoded + "&issuer=" + url.QueryEscape(totpIssuer) + "&algorithm=SHA1&digits=6&period=30"
}

// TOTPCode is the code an authenticator shows for a base32 secret at a moment. The server never needs it (it only
// checks codes); tests and operator tooling use it to act as the authenticator.
func TOTPCode(secretBase32 string, at time.Time) (string, error) {
	secret, err := base32NoPad.DecodeString(strings.ToUpper(strings.TrimSpace(secretBase32)))
	if err != nil {
		return "", err
	}
	return totpAt(secret, at.Unix()/TOTPPeriod), nil
}
