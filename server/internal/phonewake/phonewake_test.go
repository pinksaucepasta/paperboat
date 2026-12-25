package phonewake

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const phones = "https://fcm.googleapis.com/fcm/send/"

type answers struct {
	statuses []int
	seen     []*http.Request
}

func (a *answers) RoundTrip(r *http.Request) (*http.Response, error) {
	a.seen = append(a.seen, r)
	status := a.statuses[min(len(a.seen), len(a.statuses))-1]
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func waker(t *testing.T, a *answers) *Waker {
	t.Helper()
	w, err := New("new-key,old-key", "https://api.example.test")
	if err != nil {
		t.Fatal(err)
	}
	w.client, w.pause = &http.Client{Transport: a}, time.Millisecond
	return w
}

func TestWakeSendsAnEmptySignedUrgentPush(t *testing.T) {
	a := &answers{statuses: []int{http.StatusCreated}}
	w := waker(t, a)
	if gone, err := w.Wake(context.Background(), "machine_phone", phones+"token:1"); gone || err != nil {
		t.Fatalf("gone=%v err=%v", gone, err)
	}
	r := a.seen[0]
	if r.URL.String() != phones+"token:1" || r.Method != http.MethodPost || r.ContentLength != 0 || r.Header.Get("Urgency") != "high" || r.Header.Get("TTL") != "86400" || len(r.Header.Get("Topic")) != 32 {
		t.Fatalf("request %s %s %v", r.Method, r.URL, r.Header)
	}
	token, key, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
	raw, err := base64.RawURLEncoding.DecodeString(key)
	if !ok || err != nil || key != w.PublicKey() {
		t.Fatalf("authorization key %q, %v", key, err)
	}
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return public, nil }, jwt.WithValidMethods([]string{"ES256"}),
		jwt.WithAudience("https://fcm.googleapis.com"), jwt.WithSubject("https://api.example.test"), jwt.WithExpirationRequired()); err != nil {
		t.Fatal(err)
	}
}

func TestEveryInstanceHasTheSameKeyFromTheNewestEncryptionKey(t *testing.T) {
	first, second := waker(t, nil), waker(t, nil)
	other, err := New("other-key", "https://api.example.test")
	if err != nil || first.PublicKey() != second.PublicKey() || first.PublicKey() == other.PublicKey() {
		t.Fatalf("%s %s %s %v", first.PublicKey(), second.PublicKey(), other.PublicKey(), err)
	}
}

func TestWakeAnswers(t *testing.T) {
	for name, test := range map[string]struct {
		statuses []int
		address  string
		calls    int
		gone     bool
		fails    bool
	}{
		"gone":                       {[]int{410}, phones + "x", 1, true, false},
		"unknown":                    {[]int{404}, phones + "x", 1, true, false},
		"refused":                    {[]int{403}, phones + "x", 1, false, true},
		"busy, then taken":           {[]int{503, 429, 201}, phones + "x", 3, false, false},
		"busy throughout":            {[]int{500}, phones + "x", 3, false, true},
		"another path is never used": {[]int{201}, phones + "../../x", 0, true, false},
		"another host is never used": {[]int{201}, "https://push.example.test/x", 0, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := &answers{statuses: test.statuses}
			gone, err := waker(t, a).Wake(context.Background(), "machine_phone", test.address)
			if gone != test.gone || (err != nil) != test.fails || len(a.seen) != test.calls {
				t.Fatalf("gone=%v err=%v calls=%d", gone, err, len(a.seen))
			}
		})
	}
}
