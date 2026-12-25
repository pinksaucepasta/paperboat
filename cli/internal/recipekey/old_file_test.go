package recipekey

import (
	"strings"
	"testing"
)

// The key file of a build before hybridkem also held two 32-byte keys: it is refused with what to do, never read as new.
func TestAKeyFileFromBeforeHybridKeysIsRefused(t *testing.T) {
	old := `{"token_id":"abcdefgh23","private_key":"BQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQU=","machine_key":"BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc="}`
	if _, err := Parse([]byte(old)); err == nil || !strings.Contains(err.Error(), "run the recipe install again") {
		t.Fatalf("an old key file: %v", err)
	}
}
