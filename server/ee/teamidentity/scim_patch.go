package teamidentity

import (
	"cmp"
	"net/mail"
	"slices"
	"strings"

	"github.com/elimity-com/scim"
	scimerrors "github.com/elimity-com/scim/errors"
	"github.com/elimity-com/scim/schema"
	"github.com/scim2/filter-parser/v2"
)

// What a user at the provider is here: the attributes this server keeps, under their SCIM names. The provider sends more
// (telephone numbers, a password); that is accepted, so that its standard settings work, and not stored.

type scimDoc map[string]any

const (
	maxSCIMValue  = 320 // characters of one kept value
	maxSCIMEmails = 10
)

var (
	scimNameParts  = []string{"formatted", "givenName", "familyName", "middleName"}
	scimEmailParts = []string{"value", "type", "primary"}
	scimKept       = []string{"userName", "externalId", "active", "displayName", "name", "emails"}
)

func scimRefusal(detail string) error {
	return scimerrors.ScimError{ScimType: scimerrors.ScimErrorInvalidValue.ScimType, Detail: detail, Status: 400}
}

// known is the SCIM spelling of name among names, or empty: attribute names have no case.
func known(names []string, name string) string {
	if i := slices.IndexFunc(names, func(n string) bool { return strings.EqualFold(n, name) }); i >= 0 {
		return names[i]
	}
	return ""
}

func keepParts(value any, names []string) map[string]any {
	in, _ := value.(map[string]any)
	out := map[string]any{}
	for name, v := range in {
		if k := known(names, name); k != "" && v != nil {
			out[k] = v
		}
	}
	return out
}

func keepEmails(value any) []any {
	list, _ := value.([]any)
	out := []any{}
	for _, item := range list {
		if email := keepParts(item, scimEmailParts); len(email) > 0 {
			out = append(out, email)
		}
	}
	return out
}

// newSCIMDoc keeps what counts of a whole user.
func newSCIMDoc(attributes map[string]any) scimDoc {
	doc := scimDoc{}
	for name, value := range attributes {
		if k := known(scimKept, name); k != "" {
			doc.set(k, value)
		}
	}
	return doc
}

func (doc scimDoc) set(name string, value any) {
	switch name {
	case "name":
		doc[name] = keepParts(value, scimNameParts)
	case "emails":
		doc[name] = keepEmails(value)
	default:
		doc[name] = value
	}
}

func (doc scimDoc) text(name string) string { v, _ := doc[name].(string); return v }

func (doc scimDoc) active() bool { v, ok := doc["active"].(bool); return !ok || v }

// check refuses what cannot be stored, and spells the values out that count.
func (doc scimDoc) check() error {
	name := strings.TrimSpace(doc.text("userName"))
	if name == "" {
		return scimRefusal("userName is required.")
	}
	doc["userName"], doc["active"] = name, doc.active()
	emails, _ := doc["emails"].([]any)
	if len(emails) > maxSCIMEmails {
		return scimRefusal("A user can have at most 10 email addresses.")
	}
	parts, _ := doc["name"].(map[string]any)
	for _, values := range append([]any{map[string]any(doc), parts}, emails...) {
		values, _ := values.(map[string]any)
		for _, v := range values {
			if text, ok := v.(string); ok && (len([]rune(text)) > maxSCIMValue || strings.ContainsRune(text, 0)) {
				return scimRefusal("A value is longer than 320 characters or not text.")
			}
		}
	}
	return nil
}

// email is the address that finds the person: the primary one, else the work one, else the first, else the user name.
func (doc scimDoc) email() string {
	var primary, work, first string
	emails, _ := doc["emails"].([]any)
	for _, item := range emails {
		email, _ := item.(map[string]any)
		value, _ := email["value"].(string)
		kind, _ := email["type"].(string)
		if isPrimary, _ := email["primary"].(bool); isPrimary {
			primary = cmp.Or(primary, value)
		}
		if strings.EqualFold(kind, "work") {
			work = cmp.Or(work, value)
		}
		first = cmp.Or(first, value)
	}
	address := strings.ToLower(strings.TrimSpace(cmp.Or(primary, work, first, doc.text("userName"))))
	if parsed, err := mail.ParseAddress(address); err != nil || parsed.Address != address || len(address) > 254 {
		return ""
	}
	return address
}

// eachTarget calls change for every attribute an operation changes.
func eachTarget(op scim.PatchOperation, change func(path filter.Path, value any) error) error {
	if op.Path != nil {
		return change(*op.Path, op.Value)
	}
	values, ok := op.Value.(map[string]any)
	if !ok {
		return scimRefusal("An operation without a path needs attributes as its value.")
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if name == schema.ExtensionEnterpriseUser().ID {
			continue
		}
		path, err := filter.ParsePath([]byte(name))
		if err != nil {
			return scimerrors.ScimErrorInvalidPath
		}
		if err = change(path, values[name]); err != nil {
			return err
		}
	}
	return nil
}

// coreAttribute is whether the path names an attribute of the resource itself, not one of the enterprise extension.
func coreAttribute(path filter.Path) bool {
	uri := path.AttributePath.URI()
	return uri == "" || !strings.EqualFold(uri, schema.ExtensionEnterpriseUser().ID)
}

func subAttribute(path filter.Path) string {
	return cmp.Or(path.SubAttributeName(), path.AttributePath.SubAttributeName())
}

func (doc scimDoc) patch(operations []scim.PatchOperation) error {
	for _, op := range operations {
		if err := eachTarget(op, func(path filter.Path, value any) error { return doc.patchOne(op.Op, path, value) }); err != nil {
			return err
		}
	}
	return nil
}

func (doc scimDoc) patchOne(op string, path filter.Path, value any) error {
	name := known(scimKept, path.AttributePath.AttributeName)
	if !coreAttribute(path) || name == "" {
		return nil // accepted, not kept
	}
	remove, sub := op == scim.PatchOperationRemove, subAttribute(path)
	switch name {
	case "name":
		parts := map[string]any{}
		for k, v := range keepParts(doc[name], scimNameParts) {
			parts[k] = v
		}
		switch part := known(scimNameParts, sub); {
		case sub == "" && remove:
			parts = map[string]any{}
		case sub == "":
			for k, v := range keepParts(value, scimNameParts) {
				parts[k] = v
			}
		case part != "" && remove:
			delete(parts, part)
		case part != "":
			parts[part] = value
		}
		if doc[name] = parts; len(parts) == 0 {
			delete(doc, name)
		}
	case "emails":
		return doc.patchEmails(remove, op == scim.PatchOperationReplace, path, sub, value)
	default:
		if !remove {
			doc[name] = value
		} else if name == "userName" {
			return scimerrors.ScimErrorMutability
		} else if name != "active" { // without a value it stays what it is
			delete(doc, name)
		}
	}
	return nil
}

func (doc scimDoc) patchEmails(remove, replace bool, path filter.Path, sub string, value any) error {
	var emails []map[string]any
	for _, item := range keepEmails(doc["emails"]) {
		emails = append(emails, item.(map[string]any))
	}
	part := known(scimEmailParts, sub)
	if sub != "" && part == "" {
		return nil
	}
	given := keepEmails(value)
	if one, ok := value.(map[string]any); ok {
		given = []any{keepParts(one, scimEmailParts)}
	}
	matches := func(map[string]any) bool { return true }
	var wanted *filter.AttributeExpression
	if path.ValueExpression != nil {
		var ok bool
		if wanted, ok = path.ValueExpression.(*filter.AttributeExpression); !ok || wanted.Operator != filter.EQ || known(scimEmailParts, wanted.AttributePath.AttributeName) == "" {
			return scimerrors.ScimErrorInvalidFilter
		}
		matches = func(email map[string]any) bool {
			have := email[known(scimEmailParts, wanted.AttributePath.AttributeName)]
			a, isText := have.(string)
			b, _ := wanted.CompareValue.(string)
			return isText && strings.EqualFold(a, b) || !isText && have != nil && have == wanted.CompareValue
		}
	}
	switch {
	case wanted == nil && part == "" && remove:
		// Entra names the addresses to remove in the value; without one, all go.
		if len(given) == 0 {
			emails = nil
		}
		for _, gone := range given {
			emails = slices.DeleteFunc(emails, func(e map[string]any) bool { return e["value"] == gone.(map[string]any)["value"] })
		}
	case wanted == nil && part == "":
		if replace {
			emails = nil
		}
		emails = addEmails(emails, given)
	case remove && part == "":
		emails = slices.DeleteFunc(emails, matches)
	default:
		found := false
		for _, email := range emails {
			if !matches(email) {
				continue
			}
			found = true
			switch {
			case remove:
				delete(email, part)
			case part != "":
				email[part] = value
			default:
				for _, changes := range given {
					for k, v := range changes.(map[string]any) {
						email[k] = v
					}
				}
			}
		}
		if !found && !remove && wanted != nil { // Entra sets the work address of a user who has none this way
			email := map[string]any{known(scimEmailParts, wanted.AttributePath.AttributeName): wanted.CompareValue}
			if part != "" {
				email[part] = value
			} else if len(given) > 0 {
				for k, v := range given[0].(map[string]any) {
					email[k] = v
				}
			}
			emails = append(emails, email)
		}
	}
	kept := []any{}
	for _, email := range emails {
		if len(email) > 0 {
			kept = append(kept, email)
		}
	}
	doc["emails"] = kept
	return nil
}

// addEmails adds the addresses that are not there yet; a new primary one takes the place of the old.
func addEmails(emails []map[string]any, given []any) []map[string]any {
	for _, item := range given {
		email := item.(map[string]any)
		if primary, _ := email["primary"].(bool); primary {
			for _, other := range emails {
				delete(other, "primary")
			}
		}
		if i := slices.IndexFunc(emails, func(e map[string]any) bool { return e["value"] == email["value"] }); i >= 0 {
			emails[i] = email
		} else {
			emails = append(emails, email)
		}
	}
	return emails
}

// memberIDs are the users a group's members value names.
func memberIDs(value any) ([]string, error) {
	list, ok := value.([]any)
	if one, single := value.(map[string]any); single {
		list, ok = []any{one}, true
	}
	if !ok && value != nil {
		return nil, scimerrors.ScimErrorInvalidValue
	}
	ids := make([]string, 0, len(list))
	for _, item := range list {
		id, _ := keepParts(item, []string{"value"})["value"].(string)
		if id == "" || len([]rune(id)) > maxSCIMValue || strings.ContainsRune(id, 0) {
			return nil, scimRefusal("A member needs the id of a user as its value.")
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
