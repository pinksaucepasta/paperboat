package localapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

// enrollBody is P8's exact request JSON (contract A7): the session root started and root's recipe key.
const enrollBody = `{"session":{"access_token":"at","refresh_token":"rt","token_type":"Bearer","expires_in":600,` +
	`"cli_client_session_id":"cs_1","scope":"recipe"},"recipe_key":{"token_id":"abcdefgh23","recipe_private_key":"BQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQU=",` +
	`"machine_private_key":"BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc="}}`

var enrollPublic = base64.StdEncoding.EncodeToString(hybridkemtest.Public(4))

func enrollHook(t *testing.T) func(context.Context, RecipeEnrollRequest) (RecipeEnrollResult, error) {
	return func(_ context.Context, request RecipeEnrollRequest) (RecipeEnrollResult, error) {
		if request.Session.AccessToken != "at" || request.Session.CLIClientSessionID != "cs_1" || request.RecipeKey.TokenID != "abcdefgh23" ||
			!bytes.Equal(request.RecipeKey.PrivateKey, bytes.Repeat([]byte{5}, 32)) || !bytes.Equal(request.RecipeKey.Machine, bytes.Repeat([]byte{7}, 32)) {
			t.Error("the request did not arrive as sent")
		}
		return RecipeEnrollResult{MachineID: "mach_1", IdentityPublicKey: "pk", TokenID: "abcdefgh23", MachinePublicKey: enrollPublic}, nil
	}
}
