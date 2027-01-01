package passkeys

import (
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
)

func TestAnAddressWithoutANameHasNoPasskeys(t *testing.T) {
	for origin, want := range map[string]bool{
		"https://console.example.test": true, "http://app.localhost:3100": true, "http://localhost:3000": true,
		"": false, "https://203.0.113.7": false, "http://127.0.0.1:3000": false, "https://[2001:db8::1]": false,
	} {
		if app, err := Console(origin); err != nil || (app != nil) != want {
			t.Errorf("%q: %v %v", origin, app != nil, err)
		}
	}
}

func TestAPasskeyIsNamedAfterWhereItIsKept(t *testing.T) {
	made := func(aaguid string, transports ...protocol.AuthenticatorTransport) *webauthn.Credential {
		id := uuid.MustParse(aaguid)
		return &webauthn.Credential{Transport: transports, Authenticator: webauthn.Authenticator{AAGUID: id[:]}}
	}
	const unknown = "00000000-0000-0000-0000-000000000000"
	for _, c := range []struct {
		made *webauthn.Credential
		want string
	}{
		{made("bada5566-a7aa-401f-bd96-45619a55120d", protocol.Internal, protocol.Hybrid), "1Password"},
		{made(unknown, protocol.Internal), "Chrome on macOS"},
		{made(unknown, protocol.USB), "Security key"},
		{made(unknown, protocol.Hybrid), "Phone"},
	} {
		if got := nameOf(c.made, "Chrome on macOS"); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
	if got := freeName("Phone", []Passkey{{Name: "Phone"}, {Name: "Phone 2"}}); got != "Phone 3" {
		t.Errorf("the third phone is %q", got)
	}
}
