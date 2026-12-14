package reportcause

import (
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// TestFaultCarriesSharedFields keeps the deleted reporting.MissingFaultFields
// check inline: every RequiredFaultFields entry must name a Fault field by
// json tag (or snake_case field name).
func TestFaultCarriesSharedFields(t *testing.T) {
	typ := reflect.TypeOf(reporting.Fault{})
	have := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" {
			name = snakeFieldName(field.Name)
		}
		have[name] = true
	}
	var missing []string
	for _, name := range reporting.RequiredFaultFields {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("tunnel Fault lacks shared fields %v", missing)
	}
}

func snakeFieldName(name string) string {
	runes := []rune(name)
	var out []rune
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 && (!unicode.IsUpper(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			out = append(out, '_')
		}
		out = append(out, unicode.ToLower(r))
	}
	return string(out)
}
