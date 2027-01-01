package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every refusal of an API token outside its scope uses one code, "outside_token_scope": the handlers, the
// daemon (localapi.TokenScopeCode) and the CLI message table share it.
func TestTokenScopeRefusalsUseOneCode(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"token_scope_denied"`) {
			t.Fatalf("%s answers a token scope refusal with token_scope_denied; use outside_token_scope", file)
		}
	}
}
