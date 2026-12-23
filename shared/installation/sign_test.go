package installation

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
)

func signedRequest(t *testing.T, key ed25519.PrivateKey, body []byte, now time.Time) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/installation/report?part=node&x=a%20b", bytes.NewReader(body))
	signAt(req, "machine_1", key, body, now)
	return req
}

// What a machine sends over a real connection verifies on the other side as it stands.
func TestASignedRequestVerifiesOnTheServer(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	body := []byte(`{"cpu":1}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(io.LimitReader(r.Body, MaxSignedBody+1))
		id, err := MachineID(r)
		if err != nil || id != "machine_1" {
			t.Errorf("machine %q %v", id, err)
		}
		if err := Verify(r, got, public, time.Now()); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	for _, path := range []string{"/v1/installation/report", "/v1/installation/report?a=1&b=%2F+x", "/a%2Fb/c%20d?"} {
		for _, method := range []string{http.MethodPost, ""} {
			req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Method = method
			Sign(req, "machine_1", private, body)
			response, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
		}
	}
}

func TestVerifyRefusesEveryChange(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	other, _, _ := ed25519.GenerateKey(nil)
	now, body := time.Unix(1_800_000_000, 0), []byte("body")
	if err := Verify(signedRequest(t, private, body, now), body, public, now); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*http.Request){
		"machine":               func(r *http.Request) { r.Header.Set(MachineHeader, "machine_2") },
		"method":                func(r *http.Request) { r.Method = http.MethodPut },
		"path":                  func(r *http.Request) { r.URL.Path = "/v1/installation/other" },
		"query":                 func(r *http.Request) { r.URL.RawQuery = "part=node" },
		"time":                  func(r *http.Request) { r.Header.Set(TimeHeader, "1800000001") },
		"time spelled twice":    func(r *http.Request) { r.Header.Set(TimeHeader, "+1800000000") },
		"no machine":            func(r *http.Request) { r.Header.Del(MachineHeader) },
		"no time":               func(r *http.Request) { r.Header.Del(TimeHeader) },
		"no signature":          func(r *http.Request) { r.Header.Del(SignatureHeader) },
		"empty signature":       func(r *http.Request) { r.Header.Set(SignatureHeader, "") },
		"long machine":          func(r *http.Request) { r.Header.Set(MachineHeader, strings.Repeat("m", maxMachineID+1)) },
		"machine given twice":   func(r *http.Request) { r.Header.Add(MachineHeader, "machine_1") },
		"time given twice":      func(r *http.Request) { r.Header.Add(TimeHeader, r.Header.Get(TimeHeader)) },
		"signature given twice": func(r *http.Request) { r.Header.Add(SignatureHeader, r.Header.Get(SignatureHeader)) },
	} {
		r := signedRequest(t, private, body, now)
		change(r)
		if err := Verify(r, body, public, now); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
	canonical := signedRequest(t, private, body, now).Header.Get(SignatureHeader)
	for _, spelling := range append(base64urltest.NonCanonical(canonical), canonical+"=", canonical+"\n") {
		r := signedRequest(t, private, body, now)
		r.Header[SignatureHeader] = []string{spelling}
		if err := Verify(r, body, public, now); !errors.Is(err, ErrSignature) {
			t.Errorf("signature spelled %q: %v", spelling, err)
		}
	}
	if err := Verify(signedRequest(t, private, body, now), []byte("Body"), public, now); !errors.Is(err, ErrSignature) {
		t.Errorf("another body: %v", err)
	}
	if err := Verify(signedRequest(t, private, body, now), make([]byte, MaxSignedBody+1), public, now); !errors.Is(err, ErrBodyTooLarge) {
		t.Errorf("a body over the limit: %v", err)
	}
	// An unknown machine and a wrong key get the same answer.
	for _, key := range []ed25519.PublicKey{nil, {}, other} {
		if err := Verify(signedRequest(t, private, body, now), body, key, now); err != ErrSignature {
			t.Errorf("key %x: %v", key, err)
		}
	}
}

func TestVerifyBoundsTheClock(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	now := time.Unix(1_800_000_000, 0)
	for off, want := range map[time.Duration]error{
		0: nil, MaxClockDifference: nil, -MaxClockDifference: nil,
		MaxClockDifference + time.Second: ErrClock, -MaxClockDifference - time.Second: ErrClock,
	} {
		if err := Verify(signedRequest(t, private, nil, now.Add(off)), nil, public, now); !errors.Is(err, want) {
			t.Errorf("%s off: %v", off, err)
		}
	}
	// Someone without the key does not learn that the time is wrong.
	r := signedRequest(t, private, nil, now.Add(-time.Hour))
	if err := Verify(r, nil, nil, now); !errors.Is(err, ErrSignature) {
		t.Errorf("an old request of an unknown machine: %v", err)
	}
}
