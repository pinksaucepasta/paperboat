// Package phonewake wakes the app on a phone that has files waiting while the app is closed. It is standard Web Push
// (RFC 8030, signed as RFC 8292 says) to the address Google Play services gave the app, so it needs no account at Google
// and works the same on a self-hosted server. The message is empty: Google learns that a phone was woken, nothing else.
package phonewake

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

const (
	audience = "https://fcm.googleapis.com"
	attempts = 3
	// keptFor is how long Google keeps a message for a phone that is off or without internet.
	keptFor = 24 * time.Hour
)

// address is every address the server calls: the app's token at Google's push service.
var address = regexp.MustCompile(`^https://fcm\.googleapis\.com/fcm/send/[A-Za-z0-9_:-]{1,900}$`)

// ValidAddress reports whether a phone may be woken at value.
func ValidAddress(value string) bool { return address.MatchString(value) }

// Waker sends the wake-ups of one server.
type Waker struct {
	key    *ecdsa.PrivateKey
	public string
	issuer string
	client *http.Client
	pause  time.Duration // before the second attempt; doubles
}

// New makes the server's push key from its encryption key, so every instance has the same one and nothing is stored. A
// new encryption key is a new push key: a phone registers for it when the app is opened next.
func New(encryptionKey, issuer string) (*Waker, error) {
	secret := []byte(secrets.Split(encryptionKey)[0])
	for i := range 8 { // one in 2^32 outputs is no P-256 key
		raw, err := hkdf.Key(sha256.New, secret, nil, fmt.Sprintf("paperboat phone wake key %d", i), 32)
		if err != nil {
			return nil, err
		}
		key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
		if err != nil {
			continue
		}
		public, err := key.PublicKey.Bytes()
		if err != nil {
			return nil, err
		}
		return &Waker{key: key, public: base64.RawURLEncoding.EncodeToString(public), issuer: issuer, client: publicdial.Client(10 * time.Second), pause: time.Second}, nil
	}
	return nil, fmt.Errorf("the encryption key gives no push key")
}

// PublicKey is what the app registers with: only this server's messages reach the address it gets.
func (w *Waker) PublicKey() string { return w.public }

// Wake asks for the app on phoneID to be started. gone says the address is no longer the app's and is to be forgotten.
func (w *Waker) Wake(ctx context.Context, phoneID, at string) (gone bool, err error) {
	if !ValidAddress(at) {
		return true, nil
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"aud": audience, "exp": time.Now().Add(time.Hour).Unix(), "sub": w.issuer}).SignedString(w.key)
	if err != nil {
		return false, err
	}
	topic := sha256.Sum256([]byte(phoneID)) // wake-ups that wait for the same phone become one; at most 32 characters
	pause := w.pause
	for attempt := 1; ; attempt++ {
		status, err := w.send(ctx, at, token, base64.RawURLEncoding.EncodeToString(topic[:24]))
		switch {
		case err == nil && status/100 == 2:
			return false, nil
		case status == http.StatusNotFound || status == http.StatusGone:
			return true, nil
		case err == nil && status != http.StatusTooManyRequests && status < 500:
			return false, fmt.Errorf("the push service answered %d", status)
		case attempt == attempts && err != nil:
			return false, fmt.Errorf("reach the push service: %w", err)
		case attempt == attempts:
			return false, fmt.Errorf("the push service answered %d", status)
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pause):
			pause *= 2
		}
	}
}

func (w *Waker) send(ctx context.Context, at, token, topic string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, at, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "vapid t="+token+", k="+w.public)
	request.Header.Set("TTL", fmt.Sprint(int(keptFor.Seconds())))
	request.Header.Set("Urgency", "high") // a phone that sleeps gets it at once
	request.Header.Set("Topic", topic)
	response, err := w.client.Do(request)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err // without the address: whoever has it could not use it, but it names the phone
		}
		return 0, err
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}
