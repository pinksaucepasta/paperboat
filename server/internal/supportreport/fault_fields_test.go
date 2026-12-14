package supportreport

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestFaultCarriesSharedFields(t *testing.T) {
	have := map[string]bool{}
	typ := reflect.TypeOf(Fault{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		have[name] = true
	}
	for _, name := range reporting.RequiredFaultFields {
		if !have[name] {
			t.Fatalf("server Fault lacks shared field %q", name)
		}
	}
}
