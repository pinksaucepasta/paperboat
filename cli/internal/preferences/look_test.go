package preferences

import (
	"context"
	"reflect"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/tuilook"
)

func TestContextCarriesTheSameLookToTheQuestionBoxes(t *testing.T) {
	if got, want := tuilook.FromContext(context.Background()), lookOf(Default().TUI); !reflect.DeepEqual(got, want) {
		t.Fatalf("shared defaults = %+v, want %+v", got, want)
	}
	doc := Document{Version: 1, TUI: TUI{Theme: "dark", Accent: "#123456", Density: "compact", Mouse: "off", Keys: map[string]string{"up": "ctrl+u"}}}
	if got, want := tuilook.FromContext(WithContext(context.Background(), doc)), lookOf(Effective(doc).TUI); !reflect.DeepEqual(got, want) {
		t.Fatalf("look = %+v, want %+v", got, want)
	}
}

func TestValidateRejectsAnUnknownMouseValue(t *testing.T) {
	if err := Validate(Document{Version: 1, TUI: TUI{Mouse: "sometimes"}}); err == nil {
		t.Fatal("an unknown mouse value was accepted")
	}
}
