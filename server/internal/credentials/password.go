// Package credentials is what an admin and a person sign in with: the password, the authenticator (TOTP) with its recovery
// codes, and one lock for wrong tries of either. Kind says whose tables a call works on; the rules are the same.
//
// common-passwords.txt holds the most used passwords of 12 characters and more, lower case, from SecLists
// (Passwords/Common-Credentials/Pwdb_top-1000000.txt, MIT licence).
package credentials

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

const (
	MinPassword = 12
	MaxPassword = 1024 // bytes; the hash takes any length, a request does not
)

var (
	// ErrPasswordLength says a new password is shorter than MinPassword or longer than MaxPassword.
	ErrPasswordLength = errors.New("the password needs 12 or more characters")
	// ErrPasswordCommon says a new password is one of those tried first by anyone who guesses.
	ErrPasswordCommon = errors.New("this password is too common")
)

//go:embed common-passwords.txt
var commonList string

var common = sync.OnceValue(func() []string { return strings.Split(strings.TrimSpace(commonList), "\n") })

// The strength of new hashes (OWASP: argon2id with 19 MiB, two passes). Verify reads the strength of a stored hash from the
// hash and says when it is another one, so raising these numbers raises everybody's at their next sign-in.
const (
	hashMemory  = 19 * 1024 // KiB
	hashTime    = 2
	hashThreads = 1
	hashParams  = "m=19456,t=2,p=1"
	// Bounds of what Verify accepts from the database.
	maxHashMemory = 256 * 1024
	maxHashTime   = 10
)

// hashing bounds how many hashes run at once: each takes 19 MiB, and anyone may send passwords.
var hashing = make(chan struct{}, 8)

// derive waits for its turn only as long as somebody waits for the answer.
func derive(ctx context.Context, password string, salt []byte, time, memory uint32, threads uint8) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case hashing <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), salt, time, memory, threads, 32), nil
}

// CheckPassword refuses a new password that is too short, too long, or among the common ones.
func CheckPassword(password string) error {
	if len([]rune(password)) < MinPassword || len(password) > MaxPassword {
		return ErrPasswordLength
	}
	if _, found := slices.BinarySearch(common(), strings.ToLower(password)); found {
		return ErrPasswordCommon
	}
	return nil
}

// HashPassword is CheckPassword and the hash to store.
func HashPassword(ctx context.Context, password string) (string, error) {
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	return Rehash(ctx, password)
}

// Rehash is the hash with today's strength of a password that VerifyPassword just accepted.
func Rehash(ctx context.Context, password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := derive(ctx, password, salt, hashTime, hashMemory, hashThreads)
	if err != nil {
		return "", err
	}
	return "argon2id$v=19$" + hashParams + "$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key), nil
}

// NoPassword is checked in place of a password that does not exist, so that the answer takes as long. Verify's result for
// it is never a yes.
var NoPassword = "argon2id$v=19$" + hashParams + "$" + strings.Repeat("A", 22) + "$" + strings.Repeat("A", 43)

// VerifyPassword compares in constant time. outdated says that the stored hash has another strength than new ones have.
func VerifyPassword(ctx context.Context, encoded, password string) (ok, outdated bool, err error) {
	fields := strings.Split(encoded, "$")
	if len(fields) != 5 || fields[0] != "argon2id" || fields[1] != "v=19" || len(password) > MaxPassword {
		return false, false, nil
	}
	memory, time, threads, valid := parseParams(fields[2])
	salt, saltErr := base64.RawStdEncoding.DecodeString(fields[3])
	want, wantErr := base64.RawStdEncoding.DecodeString(fields[4])
	if !valid || saltErr != nil || wantErr != nil || len(salt) != 16 || len(want) != 32 {
		return false, false, nil
	}
	key, err := derive(ctx, password, salt, time, memory, threads)
	if err != nil {
		return false, false, err
	}
	return subtle.ConstantTimeCompare(key, want) == 1 && encoded != NoPassword, fields[2] != hashParams, nil
}

// Token is 256 random bits for a cookie or a link. Only its Hash is stored.
func Token() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: crypto/rand ends the program instead
	return base64.RawURLEncoding.EncodeToString(b)
}

// Hash is how a Token or a recovery code is stored: they are random, so a plain hash cannot be guessed back.
func Hash(v string) []byte { h := sha256.Sum256([]byte(v)); return h[:] }

func parseParams(s string) (memory, time uint32, threads uint8, ok bool) {
	n, err := fmt.Sscanf(s, "m=%d,t=%d,p=%d", &memory, &time, &threads)
	ok = err == nil && n == 3 && s == fmt.Sprintf("m=%d,t=%d,p=%d", memory, time, threads) &&
		memory >= 8*uint32(threads) && memory <= maxHashMemory && time >= 1 && time <= maxHashTime && threads >= 1
	return memory, time, threads, ok
}
