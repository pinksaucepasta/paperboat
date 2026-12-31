package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
)

func signConsoleClientIP(key, ip string, at time.Time) string {
	stamp := strconv.FormatInt(at.Unix(), 10)
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(ip + "|" + stamp))
	return stamp + "." + hex.EncodeToString(h.Sum(nil))
}

// G-02: sign-ins through the console get one bucket per visitor, not one for the console host;
// a client-IP header that is unsigned, badly signed or stale is ignored and stripped.
func TestConsoleClientIPSeparatesSignInBuckets(t *testing.T) {
	const key = "console-client-ip-test-key"
	now := time.Unix(1_800_000_000, 0)
	var seen []string
	handler := trustedClientNetwork(nil, consoleClientNetwork(key, nil, func() time.Time { return now },
		signInLimit(ratelimit.New(60, 2, 1000), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, resolvedRequestNetwork(r)+"/"+r.Header.Get(consoleClientIPHeader))
			w.WriteHeader(http.StatusNoContent)
		}))))
	send := func(ip, signature string) int {
		req := httptest.NewRequest("GET", "/v1/auth/workos/state", nil)
		req.RemoteAddr = "192.0.2.50:4000" // the console host
		if ip != "" {
			req.Header.Set(consoleClientIPHeader, ip)
			req.Header.Set(consoleClientIPSignatureHeader, signature)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, ip := range []string{"198.51.100.1", "198.51.100.2"} {
		for i := range 2 {
			if code := send(ip, signConsoleClientIP(key, ip, now)); code != http.StatusNoContent {
				t.Fatalf("%s attempt %d: %d", ip, i+1, code)
			}
		}
	}
	if code := send("198.51.100.1", signConsoleClientIP(key, "198.51.100.1", now)); code != http.StatusTooManyRequests {
		t.Fatalf("third sign-in from one visitor: %d", code)
	}
	if seen[0] != "198.51.100.1/" || seen[2] != "198.51.100.2/" {
		t.Fatalf("networks seen: %v", seen)
	}
	// Spoofs from a non-console caller all land in the caller's own bucket (192.0.2.50).
	spoofs := []struct{ ip, sig string }{
		{"203.0.113.9", ""},
		{"203.0.113.9", signConsoleClientIP("wrong-key", "203.0.113.9", now)},
		{"203.0.113.9", signConsoleClientIP(key, "203.0.113.10", now)},
		{"203.0.113.9", signConsoleClientIP(key, "203.0.113.9", now.Add(-10*time.Minute))},
	}
	seen = nil
	codes := []int{}
	for _, s := range spoofs {
		codes = append(codes, send(s.ip, s.sig))
	}
	if codes[0] != http.StatusNoContent || codes[1] != http.StatusNoContent || codes[2] != http.StatusTooManyRequests || codes[3] != http.StatusTooManyRequests {
		t.Fatalf("spoofed headers were trusted: codes=%v", codes)
	}
	for _, got := range seen {
		if got != "192.0.2.50/" {
			t.Fatalf("spoof reached handler as %q", got)
		}
	}
}

// A console on another machine signs with a key of its own, which ends when the machine is removed and leaves the others theirs.
func TestAPageOfARemovedMachineNamesNoVisitor(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	keys := []string{"key-of-one", "key-of-two"}
	var failed error
	reads := 0
	handler := trustedClientNetwork(nil, consoleClientNetwork("key-of-the-server", func(context.Context) ([]string, error) { reads++; return keys, failed },
		func() time.Time { return now }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(resolvedRequestNetwork(r))) })))
	seen := func(key, want string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "192.0.2.50:4000"
		req.Header.Set(consoleClientIPHeader, "198.51.100.1")
		req.Header.Set(consoleClientIPSignatureHeader, signConsoleClientIP(key, "198.51.100.1", now))
		rec := httptest.NewRecorder()
		if handler.ServeHTTP(rec, req); rec.Body.String() != want {
			t.Fatalf("signed with %s: %s, want %s", key, rec.Body, want)
		}
	}
	const visitor, page = "198.51.100.1", "192.0.2.50"
	seen("key-of-the-server", visitor)
	if reads != 0 {
		t.Fatal("the other machines were read for a page beside the server")
	}
	seen("key-of-one", visitor)
	seen("key-of-two", visitor)
	seen("no-key", page)
	if reads != 1 {
		t.Fatalf("read %d times for three requests", reads)
	}
	keys, now = []string{"key-of-two"}, now.Add(pageKeysFresh)
	seen("key-of-one", page)
	seen("key-of-two", visitor)
	seen("key-of-the-server", visitor)
	failed, now = errors.New("the database is away"), now.Add(pageKeysFresh)
	seen("key-of-two", page)
}

func TestConsoleClientIPIgnoredWithoutKey(t *testing.T) {
	now := time.Now()
	var network string
	handler := trustedClientNetwork(nil, consoleClientNetwork("", nil, time.Now, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		network = resolvedRequestNetwork(r)
	})))
	req := httptest.NewRequest("GET", "/v1/auth/workos/state", nil)
	req.RemoteAddr = "192.0.2.50:4000"
	req.Header.Set(consoleClientIPHeader, "198.51.100.1")
	req.Header.Set(consoleClientIPSignatureHeader, signConsoleClientIP("", "198.51.100.1", now))
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if network != "192.0.2.50" {
		t.Fatalf("network = %q", network)
	}
}
