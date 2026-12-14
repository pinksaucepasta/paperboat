package reportcause

import (
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// missingFaultFields is the deleted reporting.MissingFaultFields reproduced as a
// test-only oracle: RequiredFaultFields absent from fault's json tags (else snake_case).
func missingFaultFields(fault any) []string {
	typ := reflect.TypeOf(fault)
	have := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" {
			name = snakeField(field.Name)
		}
		have[name] = true
	}
	var missing []string
	for _, name := range reporting.RequiredFaultFields {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

func snakeField(name string) string {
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

func TestFaultCarriesSharedFields(t *testing.T) {
	if missing := missingFaultFields(reporting.Fault{}); len(missing) != 0 {
		t.Fatalf("relay Fault lacks shared fields %v", missing)
	}
}
