// Package base64url decodes unpadded base64url values that authenticate something (credentials, signatures, proofs
// and keys received from outside), where every value must have exactly one accepted spelling.
package base64url

import (
	"encoding/base64"
	"strings"
)

// Decode decodes s and refuses every spelling but the canonical one. base64.RawURLEncoding accepts non-zero trailing
// bits and skips CR and LF anywhere; Strict() refuses the trailing bits but still skips CR and LF.
func Decode(s string) ([]byte, error) {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return nil, base64.CorruptInputError(i)
	}
	return base64.RawURLEncoding.Strict().DecodeString(s)
}
