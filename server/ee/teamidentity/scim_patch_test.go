package teamidentity

import (
	"encoding/json"
	"testing"

	"github.com/elimity-com/scim"
	"github.com/scim2/filter-parser/v2"
)

// The changes Okta and Entra send, on what is kept of a user.
func TestSCIMUserPatch(t *testing.T) {
	const start = `{"userName":"a@example.test","active":true,"name":{"givenName":"A"},"emails":[{"value":"a@example.test","type":"work","primary":true}]}`
	for _, tc := range []struct{ name, op, path, value, want, email string }{
		{"whole value without a path", "replace", "", `{"active":false}`, `{"active":false,"emails":[{"primary":true,"type":"work","value":"a@example.test"}],"name":{"givenName":"A"},"userName":"a@example.test"}`, "a@example.test"},
		{"path as a key", "replace", "", `{"name.familyName":"B","displayName":"A B"}`, `{"active":true,"displayName":"A B","emails":[{"primary":true,"type":"work","value":"a@example.test"}],"name":{"familyName":"B","givenName":"A"},"userName":"a@example.test"}`, "a@example.test"},
		{"the work address", "replace", `emails[type eq "work"].value`, `"new@example.test"`, `{"active":true,"emails":[{"primary":true,"type":"work","value":"new@example.test"}],"name":{"givenName":"A"},"userName":"a@example.test"}`, "new@example.test"},
		{"an address of a kind that is not there", "add", `emails[type eq "home"].value`, `"h@example.test"`, `{"active":true,"emails":[{"primary":true,"type":"work","value":"a@example.test"},{"type":"home","value":"h@example.test"}],"name":{"givenName":"A"},"userName":"a@example.test"}`, "a@example.test"},
		{"no addresses left: the user name counts", "remove", "emails", `null`, `{"active":true,"emails":[],"name":{"givenName":"A"},"userName":"a@example.test"}`, "a@example.test"},
		{"an attribute that is not kept", "add", "title", `"Boss"`, `{"active":true,"emails":[{"primary":true,"type":"work","value":"a@example.test"}],"name":{"givenName":"A"},"userName":"a@example.test"}`, "a@example.test"},
		{"active without a value stays", "remove", "active", `null`, `{"active":true,"emails":[{"primary":true,"type":"work","value":"a@example.test"}],"name":{"givenName":"A"},"userName":"a@example.test"}`, "a@example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc scimDoc
			if err := json.Unmarshal([]byte(start), &doc); err != nil {
				t.Fatal(err)
			}
			op := scim.PatchOperation{Op: tc.op}
			if err := json.Unmarshal([]byte(tc.value), &op.Value); err != nil {
				t.Fatal(err)
			}
			if tc.path != "" {
				path, err := filter.ParsePath([]byte(tc.path))
				if err != nil {
					t.Fatal(err)
				}
				op.Path = &path
			}
			if err := doc.patch([]scim.PatchOperation{op}); err != nil {
				t.Fatal(err)
			}
			if err := doc.check(); err != nil {
				t.Fatal(err)
			}
			if got, _ := json.Marshal(doc); string(got) != tc.want || doc.email() != tc.email {
				t.Fatalf("got  %s (%s)\nwant %s (%s)", got, doc.email(), tc.want, tc.email)
			}
		})
	}
	if (scimDoc{"userName": "no address"}).email() != "" || (scimDoc{"userName": "Name <a@example.test>"}).email() != "" {
		t.Fatal("a user name that is no address was taken for one")
	}
	if (scimDoc{"userName": " "}).check() == nil {
		t.Fatal("a user without a name was accepted")
	}
}
