// Package passkeystest is a browser with a passkey, for tests.
package passkeystest

import (
	"encoding/json"
	"net/url"

	"github.com/descope/virtualwebauthn"
)

// Key is one passkey. Change a field to do what an attacker or a broken browser would.
type Key struct {
	Site       virtualwebauthn.RelyingParty
	Device     virtualwebauthn.Authenticator
	Credential virtualwebauthn.Credential
}

// New is a passkey-to-be for the site at origin.
func New(origin string) *Key {
	at, err := url.Parse(origin)
	if err != nil {
		panic(err)
	}
	return &Key{Site: virtualwebauthn.RelyingParty{Name: "Paperboat", ID: at.Hostname(), Origin: origin},
		Device: virtualwebauthn.NewAuthenticator(), Credential: virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)}
}

func text(options any) string {
	raw, err := json.Marshal(options)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// Challenge is what the options ask to sign.
func (k *Key) Challenge(options any) string {
	var asked struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal([]byte(text(options)), &asked); err != nil {
		panic(err)
	}
	return asked.Challenge
}

// Make is what navigator.credentials.create answers.
func (k *Key) Make(options any) []byte {
	asked, err := virtualwebauthn.ParseAttestationOptions(text(options))
	if err != nil {
		panic(err)
	}
	k.Device.Options.UserHandle = []byte(asked.UserID)
	return []byte(virtualwebauthn.CreateAttestationResponse(k.Site, k.Device, k.Credential, *asked))
}

// Use is what navigator.credentials.get answers.
func (k *Key) Use(options any) []byte {
	asked, err := virtualwebauthn.ParseAssertionOptions(text(options))
	if err != nil {
		panic(err)
	}
	return []byte(virtualwebauthn.CreateAssertionResponse(k.Site, k.Device, k.Credential, *asked))
}
