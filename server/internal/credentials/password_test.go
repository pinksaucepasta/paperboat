package credentials

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPasswordHash(t *testing.T) {
	const password = "a sufficiently long operator password"
	encoded, err := HashPassword(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, "argon2id$") || strings.Contains(encoded, "sufficiently") {
		t.Fatal("password was not protected")
	}
	if ok, outdated, _ := VerifyPassword(t.Context(), encoded, password); !ok || outdated {
		t.Fatalf("correct password: ok=%v outdated=%v", ok, outdated)
	}
	if ok, _, _ := VerifyPassword(t.Context(), encoded, "a different operator password"); ok {
		t.Fatal("wrong password accepted")
	}
}

func TestNewPasswordsAreLongAndNotCommon(t *testing.T) {
	if err := CheckPassword("short"); !errors.Is(err, ErrPasswordLength) {
		t.Fatalf("short: %v", err)
	}
	if err := CheckPassword(strings.Repeat("x", MaxPassword+1)); !errors.Is(err, ErrPasswordLength) {
		t.Fatalf("too long: %v", err)
	}
	if !slices.IsSorted(common()) || len(common()) < 5000 {
		t.Fatalf("the common list must be sorted for its search: %d entries", len(common()))
	}
	for _, entry := range common() {
		if len([]rune(entry)) < MinPassword || entry != strings.ToLower(entry) {
			t.Fatalf("entry %q can never match", entry)
		}
	}
	if err := CheckPassword(strings.ToUpper(common()[0])); !errors.Is(err, ErrPasswordCommon) {
		t.Fatalf("common: %v", err)
	}
}

// Raising the strength later reaches everybody: a hash with another strength still works and says that it is weaker.
func TestAHashOfAnotherStrengthIsOutdated(t *testing.T) {
	salt := []byte("0123456789abcdef")
	key, err := derive(t.Context(), "correct horse battery", salt, 1, 64, 1)
	if err != nil {
		t.Fatal(err)
	}
	weak := "argon2id$v=19$m=64,t=1,p=1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key)
	if ok, outdated, _ := VerifyPassword(t.Context(), weak, "correct horse battery"); !ok || !outdated {
		t.Fatalf("ok=%v outdated=%v", ok, outdated)
	}
	for _, bad := range []string{"", "!", NoPassword, strings.Replace(weak, "m=64", "m=9999999", 1), strings.Replace(weak, "t=1", "t=0", 1), strings.Replace(weak, "p=1", "p=0", 1)} {
		if ok, _, _ := VerifyPassword(t.Context(), bad, "correct horse battery"); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

// Requests nobody waits for any more must not keep their place in the queue for the hash.
func TestHashingStopsWithTheRequest(t *testing.T) {
	for range cap(hashing) {
		hashing <- struct{}{}
	}
	defer func() {
		for range cap(hashing) {
			<-hashing
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := VerifyPassword(ctx, NoPassword, "a long enough password"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a full queue: %v", err)
	}
}
