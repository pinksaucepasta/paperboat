package teamidentity

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/elimity-com/scim/schema"
)

const olderSCIM = "urn:scim:schemas:core:1.0"

var enterpriseUser = schema.ExtensionEnterpriseUser().ID

// standardSCIM rewrites the body of a provider that writes the shapes before SCIM 2.0, which OneLogin's documentation shows,
// into the ones the library reads. authentik patches a group with the whole of it, "schemas" too, which the library takes for
// an attribute it does not know. It does not know a path that is only the address of the enterprise extension either (RFC 7644,
// section 3.5.2), of which nothing is kept. Any other body stays as it is.
func standardSCIM(method, path string, body []byte) []byte {
	var in map[string]any
	if !bytes.Contains(body, []byte(olderSCIM)) && method != http.MethodPatch || json.Unmarshal(body, &in) != nil {
		return body
	}
	members, _ := in["members"].([]any)
	operations, _ := in["Operations"].([]any)
	switch {
	case operations != nil:
		found := false
		for _, item := range operations {
			operation, _ := item.(map[string]any)
			value, whole := operation["value"].(map[string]any)
			if path, _ := operation["path"].(string); strings.EqualFold(path, enterpriseUser) && (whole || operation["value"] == nil) {
				delete(operation, "path")
				operation["op"], operation["value"] = "add", map[string]any{enterpriseUser: map[string]any{}}
				found = true
				continue
			}
			if _, there := value["schemas"]; there && operation["path"] == nil {
				delete(value, "schemas")
				found = true
			}
		}
		if !found {
			return body
		}
	case method == http.MethodPatch && members != nil && bytes.Contains(body, []byte(olderSCIM)):
		// Members to add, and those to remove with a word of their own.
		operations = []any{}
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
