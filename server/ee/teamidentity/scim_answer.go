package teamidentity

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/elimity-com/scim/schema"
)

// What the library's answers lack of the standard (RFC 7643, 7644): the server describes itself as it is, and a provider gets
// only the attributes it asks for.

type heldAnswer struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (h *heldAnswer) WriteHeader(status int)      { h.status = status }
func (h *heldAnswer) Write(p []byte) (int, error) { return h.body.Write(p) }

func standardAnswers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, scimPath+"/"), "/")
		var mend func(answer map[string]any)
		switch kind {
		case "ServiceProviderConfig", "ResourceTypes", "Schemas":
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				writeSCIMError(w, http.StatusMethodNotAllowed, "This can only be read.")
				return
			}
			mend = map[string]func(map[string]any){"ServiceProviderConfig": withoutEmptyAddresses, "Schemas": keptAttributes,
				"ResourceTypes": func(published map[string]any) { delete(published, "schemaExtensions") }}[kind]
		case "Users", "Groups":
			wanted, unwanted := askedAttributes(r)
			if kind == "Users" || len(wanted)+len(unwanted) > 0 {
				mend = func(answer map[string]any) {
					if named, ok := answer["schemas"].([]any); ok && kind == "Users" { // the library names the extension for everybody
						answer["schemas"] = slices.DeleteFunc(named, func(id any) bool { return id == enterpriseUser })
					}
					if len(wanted)+len(unwanted) > 0 {
						onlyAsked(answer, wanted, unwanted)
					}
				}
			}
		}
		if mend == nil {
			next.ServeHTTP(w, r)
			return
		}
		held := &heldAnswer{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(held, r)
		body := held.body.Bytes()
		var answer map[string]any
		if held.status < 300 && json.Unmarshal(body, &answer) == nil {
			resources, isList := answer["Resources"].([]any)
			if all := len(resources); isList && kind == "Schemas" { // nothing is kept of the extension, so it is not offered
				resources = slices.DeleteFunc(resources, func(item any) bool { one, _ := item.(map[string]any); return one["id"] == enterpriseUser })
				answer["Resources"] = resources
				if total, ok := answer["totalResults"].(float64); ok {
					answer["totalResults"] = int(total) - all + len(resources)
				}
			}
			if !isList {
				resources = []any{answer}
			}
			for _, one := range resources {
				if one, ok := one.(map[string]any); ok {
					mend(one)
				}
			}
			if mended, err := json.Marshal(answer); err == nil {
				body = mended
			}
		}
		w.WriteHeader(held.status)
		_, _ = w.Write(body)
	})
}

// withoutEmptyAddresses leaves out an address the server has none of; the library writes it empty.
func withoutEmptyAddresses(config map[string]any) {
	schemes, _ := config["authenticationSchemes"].([]any)
	for _, part := range append([]any{config}, schemes...) {
		fields, _ := part.(map[string]any)
		for _, name := range []string{"documentationUri", "specUri"} {
			if fields[name] == "" {
				delete(fields, name)
			}
		}
	}
}

// keptAttributes leaves in a published schema what this server keeps and gives back (scimKept). The others are accepted all the
// same, so that a provider's standard settings work.
func keptAttributes(published map[string]any) {
	kept := map[any]map[string][]string{
		schema.CoreUserSchema().ID:  {"userName": nil, "externalId": nil, "active": nil, "displayName": nil, "name": scimNameParts, "emails": scimEmailParts},
		schema.CoreGroupSchema().ID: {"displayName": nil, "externalId": nil, "members": {"value", "$ref", "type"}},
	}[published["id"]]
	if kept == nil {
		return
	}
	attributes, _ := published["attributes"].([]any)
	published["attributes"] = slices.DeleteFunc(attributes, func(item any) bool {
		attribute, _ := item.(map[string]any)
		name, _ := attribute["name"].(string)
		parts, ok := kept[name]
		if !ok {
			return true
		}
		if subs, _ := attribute["subAttributes"].([]any); len(subs) > 0 {
			attribute["subAttributes"] = slices.DeleteFunc(subs, func(item any) bool {
				sub, _ := item.(map[string]any)
				name, _ := sub["name"].(string)
				if kinds := map[string]string{"$ref": "referenceTypes", "type": "canonicalValues"}[name]; attribute["name"] == "members" && kinds != "" {
					sub[kinds] = []string{"User"} // a group has people in it, no groups
				}
				return !slices.Contains(parts, name)
			})
		}
		return false
	})
}

// askedAttributes are the attributes a request wants, or does not want, in the answer.
func askedAttributes(r *http.Request) (wanted, unwanted []string) {
	clean := func(parameter string) (out []string) {
		for _, name := range strings.Split(r.URL.Query().Get(parameter), ",") {
			name = strings.ToLower(strings.TrimSpace(name))
			for _, id := range []string{schema.CoreUserSchema().ID, schema.CoreGroupSchema().ID} {
				name = strings.TrimPrefix(name, strings.ToLower(id)+":")
			}
			if name != "" {
				out = append(out, name)
			}
		}
		return out
	}
	return clean("attributes"), clean("excludedAttributes")
}

// onlyAsked leaves in a resource what was wanted, or without a wish everything but the unwanted. Its id and schemas always stay.
func onlyAsked(resource map[string]any, wanted, unwanted []string) {
	for name, value := range resource {
		lower := strings.ToLower(name)
		if lower == "id" || lower == "schemas" {
			continue
		}
		list := unwanted
		if len(wanted) > 0 {
			list = wanted
		}
		whole, parts := slices.Contains(list, lower), []string(nil)
		for _, asked := range list {
			if part, ok := strings.CutPrefix(asked, lower+"."); ok {
				parts = append(parts, part)
			}
		}
		switch {
		case len(wanted) == 0 && whole, len(wanted) > 0 && !whole && len(parts) == 0:
			delete(resource, name)
		case !whole && len(parts) > 0:
			items, many := value.([]any)
			if !many {
				items = []any{value}
			}
			for _, item := range items {
				item, _ := item.(map[string]any)
				for part := range item {
					if slices.Contains(parts, strings.ToLower(part)) != (len(wanted) > 0) {
						delete(item, part)
					}
				}
			}
		}
	}
}
