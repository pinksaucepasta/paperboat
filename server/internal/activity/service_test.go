package activity

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// Report §4 T4: parseCursor's foreign-scope, oversized and non-canonical branches had no test (only garbage
// rejection survived via HTTP). A cursor minted for one workspace must never page another, an oversized cursor
// must refuse before decoding arithmetic, and only the exact canonical encoding cursor() produces may parse.
func TestParseCursorRejectsForeignOversizedAndNonCanonicalCursors(t *testing.T) {
	scope := "personal:user_1"

	valid := cursor(scope, 42)
	if n, err := parseCursor(scope, valid); err != nil || n != 42 {
		t.Fatalf("valid round-trip: n=%d err=%v, want 42", n, err)
	}
	if n, err := parseCursor(scope, ""); err != nil || n != 0 {
		t.Fatalf("empty cursor: n=%d err=%v, want 0", n, err)
	}

	reject := func(name, forScope, value string) {
		t.Helper()
		if n, err := parseCursor(forScope, value); n != 0 || !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: n=%d err=%v, want ErrInvalid", name, n, err)
		}
	}
	reject("foreign scope", "personal:user_2", valid)
	reject("513 chars", scope, strings.Repeat("A", 513))
	reject("oversized sequence", scope, base64.RawURLEncoding.EncodeToString([]byte(scope+":"+strings.Repeat("9", 600))))
	reject("padded encoding", scope, base64.StdEncoding.EncodeToString([]byte(scope+":7")))
	reject("leading zeros", scope, base64.RawURLEncoding.EncodeToString([]byte(scope+":0042")))
	reject("zero sequence", scope, cursor(scope, 0))
	reject("garbage", scope, "!!!not-base64!!!")

	if err := (Query{Cursor: strings.Repeat("a", 513)}).Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized Query cursor: err=%v, want ErrInvalid", err)
	}
	if err := (Query{Cursor: valid}).Validate(); err != nil {
		t.Fatalf("valid Query cursor refused: %v", err)
	}
}
