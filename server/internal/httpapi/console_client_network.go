package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

// The console calls the API from its own host, so without help every browser sign-in shares the
// console's network bucket (G-02). The console forwards the visitor's IP with an HMAC over
// "ip|unix-seconds" keyed by the shared console client-IP key; the API trusts it only when the
// signature matches and the time is within consoleClientIPSkew. Anyone else's header is dropped.
const (
	consoleClientIPHeader          = "X-Paperboat-Client-IP"
	consoleClientIPSignatureHeader = "X-Paperboat-Client-IP-Signature"
	consoleClientIPSkew            = 5 * time.Minute
)

func consoleClientNetwork(key string, now func() time.Time, next http.Handler) http.Handler {
	secret := []byte(strings.TrimSpace(key))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, signature := r.Header.Get(consoleClientIPHeader), r.Header.Get(consoleClientIPSignatureHeader)
		r.Header.Del(consoleClientIPHeader)
		r.Header.Del(consoleClientIPSignatureHeader)
		if len(secret) > 0 && ip != "" {
			if client, ok := verifyConsoleClientIP(secret, ip, signature, now()); ok {
				ctx := context.WithValue(r.Context(), requestNetworkContextKey{}, client)
				ctx = audit.WithClient(ctx, audit.Client{IP: client, UserAgent: r.UserAgent()})
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// verifyConsoleClientIP checks a "<unix>.<hex hmac>" signature over "ip|unix".
func verifyConsoleClientIP(secret []byte, ip, signature string, now time.Time) (string, bool) {
	parsed := net.ParseIP(ip)
	stamp, mac, found := strings.Cut(signature, ".")
	if parsed == nil || !found || len(stamp) > 12 || len(mac) != 64 {
		return "", false
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return "", false
	}
	if d := now.Sub(time.Unix(seconds, 0)); d > consoleClientIPSkew || d < -consoleClientIPSkew {
		return "", false
	}
	got, err := hex.DecodeString(mac)
	if err != nil {
		return "", false
	}
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(ip + "|" + stamp))
	if !hmac.Equal(got, h.Sum(nil)) {
		return "", false
	}
	return parsed.String(), true
}
