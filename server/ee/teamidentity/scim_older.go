package teamidentity

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

const olderSCIM = "urn:scim:schemas:core:1.0"

// standardSCIM rewrites the body of a provider that writes the shapes before SCIM 2.0, which OneLogin's documentation shows,
// into the ones the library reads. Any other body stays as it is.
func standardSCIM(method, path string, body []byte) []byte {
	var in map[string]any
	if !bytes.Contains(body, []byte(olderSCIM)) || json.Unmarshal(body, &in) != nil {
		return body
	}
	members, _ := in["members"].([]any)
	switch {
	case method == http.MethodPatch && in["Operations"] == nil:
		// Members to add, and those to remove with a word of their own.
		operations := []any{}
		for _, item := range members {
			member, _ := item.(map[string]any)
			op := "add"
			switch word, _ := member["operation"].(string); strings.ToLower(word) {
			case "":
			case "remove", "delete":
				op = "remove"
			default:
				return body // refused, not guessed
			}
			operations = append(operations, map[string]any{"op": op, "path": "members", "value": []any{map[string]any{"value": member["value"]}}})
		}
		in = map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": operations}
	case method != http.MethodPatch:
		kind := "User"
		if strings.HasPrefix(path, scimPath+"/Groups") {
			kind = "Group"
		}
		in["schemas"] = []string{"urn:ietf:params:scim:schemas:core:2.0:" + kind}
		if one, ok := in["emails"].(map[string]any); ok {
			in["emails"] = []any{one}
		}
	}
	out, err := json.Marshal(in)
	if err != nil {
		return body
	}
	return out
}
