package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
)

// The access line names the machine a helper, machine or node request claims to be and a short keyed hash of the
// credential it presented, so a client stuck in a refusal loop can be found and grouped from logs alone. Neither ever
// takes part in an auth decision: both are read from the raw request, before and apart from verification.

// credentialLogKey keys the credential hash. It is random per process, so a hash means nothing outside this process's
// logs and cannot be checked against a guessed credential offline.
var credentialLogKey = func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
}()

const (
	maxLoggedCredential = 16 << 10 // longer headers are not hashed or decoded
	maxClaimSegment     = 8 << 10  // base64url payload segment of a paperboat credential
	maxClaimedID        = 64
)

// credentialLog is the request's presented credential, captured before the handler runs (a handler may consume or
// delete headers). Fields stay raw until the end line is written, so a request without credentials costs nothing.
type credentialLog struct {
	identity, bearer, proof string
	// body is a credential the handler found in the request body. Atomic: the timeout middleware lets the end line be
	// written while the handler's goroutine is still running.
	body atomic.Pointer[string]
}

type credentialLogContextKey struct{}

func captureCredentialLog(r *http.Request) *credentialLog {
	c := &credentialLog{
		identity: r.Header.Get("X-Paperboat-Machine-Identity"),
		proof:    r.Header.Get("X-Paperboat-Machine-Proof"),
	}
	if auth := r.Header.Get("Authorization"); auth != "" {
		if scheme, token, ok := strings.Cut(strings.TrimSpace(auth), " "); ok && strings.EqualFold(scheme, "Bearer") {
			c.bearer = token
		}
	}
	return c
}

// noteBodyCredential records, for the access line, a credential the request carried in its body (helper enrollment).
func noteBodyCredential(ctx context.Context, credential string) {
	if c, ok := ctx.Value(credentialLogContextKey{}).(*credentialLog); ok && c != nil {
		c.body.Store(&credential)
	}
}

// attrs are the access-line fields: claimed_machine_id (unverified, from the credential's own payload) or, for a
// proof-only renewal, claimed_helper_id, and credential_hash. Empty when no machine credential was presented.
func (c *credentialLog) attrs() []any {
	if c == nil {
		return nil
	}
	body := ""
	if noted := c.body.Load(); noted != nil {
		body = *noted
	}
	stable := ""
	for _, candidate := range []string{c.identity, c.bearer, body} {
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			stable = candidate
			break
		}
	}
	var out []any
	if stable != "" && len(stable) <= maxLoggedCredential {
		if id := claimedID(credentialPayload(stable), "machine_id"); id != "" {
			out = append(out, "claimed_machine_id", id)
		}
		out = append(out, "credential_hash", credentialHash(stable))
		return out
	}
	// A proof alone (helper identity renewal) differs on every request; the helper it names is what repeats.
	if proof := strings.TrimSpace(c.proof); proof != "" && len(proof) <= maxLoggedCredential {
		if id := claimedID(proofPayload(proof), "helper_id"); id != "" {
			out = append(out, "claimed_helper_id", id)
		}
	}
	return out
}

func credentialHash(credential string) string {
	mac := hmac.New(sha256.New, credentialLogKey)
	mac.Write([]byte(credential))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

// credentialPayload is the decoded claims segment of a header.payload.signature credential, or nil.
func credentialPayload(token string) []byte {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(parts[1]) > maxClaimSegment {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	return payload
}

// proofPayload is the decoded payload of a machine proof envelope (base64url JSON {alg, payload, signature}), or nil.
func proofPayload(header string) []byte {
	encoded, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return nil
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	if json.Unmarshal(encoded, &envelope) != nil || len(envelope.Payload) > maxClaimSegment {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(envelope.Payload)
	if err != nil {
		return nil
	}
	return payload
}

// claimedID reads one string field from an unverified payload and keeps it only if it is a bounded identifier.
func claimedID(payload []byte, field string) string {
	if len(payload) == 0 {
		return ""
	}
	var claims map[string]json.RawMessage
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	var id string
	if json.Unmarshal(claims[field], &id) != nil || !loggableID(id) {
		return ""
	}
	return id
}

func loggableID(id string) bool {
	if id == "" || len(id) > maxClaimedID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
