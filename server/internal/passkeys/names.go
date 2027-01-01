package passkeys

import (
	"slices"
	"strconv"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
)

// managers names the places most passkeys are kept in, by what they say they are (AAGUID). Any other is named after the browser.
// Source: github.com/passkeydeveloper/passkey-authenticator-aaguids.
var managers = map[string]string{
	"fbfc3007-154e-4ecc-8c0b-6e020557d7bd": "Apple Passwords",
	"dd4ec289-e01d-41c9-bb89-70fa845d4bf2": "Apple Passwords",
	"ea9b8d66-4d01-1d21-3ce4-b6b48cb575d4": "Google Password Manager",
	"08987058-cadc-4b81-b6e1-30de50dcbe96": "Windows Hello",
	"9ddd1817-af5a-4672-a2b9-3e3dd95000a9": "Windows Hello",
	"6028b017-b1d4-4c02-b4b3-afcdafc96bb2": "Windows Hello",
	"53414d53-554e-4700-0000-000000000000": "Samsung Pass",
	"bada5566-a7aa-401f-bd96-45619a55120d": "1Password",
	"d548826e-79b4-db40-a3d8-11116f7e8349": "Bitwarden",
	"531126d6-e717-415c-9320-3d9aa6981239": "Dashlane",
	"50726f74-6f6e-5061-7373-50726f746f6e": "Proton Pass",
	"fdb141b2-5d84-443e-8a35-4698c205a502": "KeePassXC",
}

// nameOf is what the person would call a new passkey.
func nameOf(made *webauthn.Credential, browser string) string {
	if id, err := uuid.FromBytes(made.Authenticator.AAGUID); err == nil && managers[id.String()] != "" {
		return managers[id.String()]
	}
	switch {
	case slices.Contains(made.Transport, protocol.Hybrid) && !slices.Contains(made.Transport, protocol.Internal):
		return "Phone"
	case slices.Contains(made.Transport, protocol.USB) || slices.Contains(made.Transport, protocol.NFC):
		return "Security key"
	case browser != "":
		return browser
	}
	return "Passkey"
}

// freeName is "Mac 2" for the second one.
func freeName(name string, have []Passkey) string {
	for i, next := 2, name; ; i++ {
		if !slices.ContainsFunc(have, func(p Passkey) bool { return p.Name == next }) {
			return next
		}
		next = name + " " + strconv.Itoa(i)
	}
}
