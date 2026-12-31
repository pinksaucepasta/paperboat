package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

// The console calls the API from its own host, so without help every browser sign-in shares the
// console's network bucket (G-02). The console forwards the visitor's IP with an HMAC over
// "ip|unix-seconds" keyed by the console client-IP key; the API trusts it only when the
// signature matches and the time is within consoleClientIPSkew. Anyone else's header is dropped.
const (
	consoleClientIPHeader          = "X-Paperboat-Client-IP"
	consoleClientIPSignatureHeader = "X-Paperboat-Client-IP-Signature"
	consoleClientIPSkew            = 5 * time.Minute
)

// more are the keys of the consoles and admin panels on other machines (installation.Machines.PageKeys), nil where there are none.
func consoleClientNetwork(key string, more func(context.Context) ([]string, error), now func() time.Time, next http.Handler) http.Handler {
	pages := &pageKeys{read: more, now: now}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, signature := r.Header.Get(consoleClientIPHeader), r.Header.Get(consoleClientIPSignatureHeader)
		r.Header.Del(consoleClientIPHeader)
		r.Header.Del(consoleClientIPSignatureHeader)
		if key := strings.TrimSpace(key); key != "" && ip != "" {
			client, ok := verifyConsoleClientIP([]byte(key), ip, signature, now())
			if !ok {
				client, ok = pages.verify(r.Context(), ip, signature)
			}
			if ok {
				ctx := context.WithValue(r.Context(), requestNetworkContextKey{}, client)
				ctx = audit.WithClient(ctx, audit.Client{IP: client, UserAgent: r.UserAgent()})
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// pageKeysFresh is how long a removed machine's key may still count: the keys are not read for every request.
const pageKeysFresh = 5 * time.Second

type pageKeys struct {
	read func(context.Context) ([]string, error)
	now  func() time.Time
	mu   sync.Mutex
	keys []string
	at   time.Time
}

func (p *pageKeys) verify(ctx context.Context, ip, signature string) (string, bool) {
	for _, key := range p.current(ctx) {
		if client, ok := verifyConsoleClientIP([]byte(key), ip, signature, p.now()); ok {
			return client, true
		}
	}
	return "", false
}

// current are the keys that count; none when they cannot be read, so that the visitor has the page's address meanwhile.
func (p *pageKeys) current(ctx context.Context) []string {
	if p.read == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if age := p.now().Sub(p.at); age >= 0 && age < pageKeysFresh {
		return p.keys
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	keys, err := p.read(ctx)
	if err != nil {
		//paperboat:allow-source-policy sensitive-log owner=httpapi reason=fixed-text-and-database-error-only
		slog.WarnContext(ctx, "the keys of the pages on other machines were not read", "error", err)
		keys = nil
	}
	p.keys, p.at = keys, p.now()
	return p.keys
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
