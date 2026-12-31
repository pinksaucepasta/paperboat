package oidclogin

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestGroupsClaim(t *testing.T) {
	many := make([]string, maxGroups+1)
	for i := range many {
		many[i] = fmt.Sprintf(`"g%d"`, i)
	}
	for _, in := range []struct {
		what, claims string
		names        []string
		sent, wrong  bool
	}{
		{"no claim", `{}`, nil, false, false},
		{"null", `{"groups":null}`, nil, false, false},
		{"none", `{"groups":[]}`, nil, true, false},
		{"twice, unsorted, one unusable", `{"groups":["b","a","b",""," c"]}`, []string{"a", "b"}, true, false},
		{"one as text", `{"groups":"Engineering"}`, []string{"Engineering"}, true, false},
		{"empty text", `{"groups":""}`, nil, true, false},
		{"numbers", `{"groups":[1,2]}`, nil, true, true},
		{"an object", `{"groups":{"a":true}}`, nil, true, true},
		{"too many for us", `{"groups":[` + strings.Join(many, ",") + `]}`, nil, true, true},
		{"too many for Entra", `{"_claim_names":{"groups":"src1"},"_claim_sources":{"src1":{"endpoint":"https://graph.example.test"}}}`, nil, true, true},
		{"too many for Entra, short form", `{"hasgroups":true}`, nil, true, true},
		{"not too many for Entra", `{"hasgroups":false,"groups":["a"]}`, []string{"a"}, true, false},
	} {
		var said claims
		if err := json.Unmarshal([]byte(in.claims), &said); err != nil {
			t.Fatalf("%s: %v", in.what, err)
		}
		got := said.read()
		if !slices.Equal(got.Names, in.names) || got.Sent != in.sent || (got.Problem != "") != in.wrong {
			t.Errorf("%s = %+v", in.what, got)
		}
	}
}
