// Package base64urltest makes non-canonical spellings of base64url values for tests of strict decoders.
package base64urltest

import "strings"

const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// NonCanonical returns spellings of s that a lenient decoder reads as the same bytes: s with "\n" inserted, and,
// when s ends in unused bits (len(s)%4 != 0), s with its last character's lowest, unused bit flipped.
func NonCanonical(s string) []string {
	out := []string{s[:len(s)/2] + "\n" + s[len(s)/2:]}
	if len(s)%4 != 0 {
		last := strings.IndexByte(alphabet, s[len(s)-1])
		out = append(out, s[:len(s)-1]+string(alphabet[last^1]))
	}
	return out
}
