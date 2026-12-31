package configsync

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// Telemetry walks Unwrap only, so a parse cause has to stay in the error tree.
func TestParseSourceConfigKeepsParseCause(t *testing.T) {
	_, err := ParseSourceConfig([]byte(`{"automatic_updates":`), DefaultSourceConfigLimits())
	if !errors.Is(err, ErrSourceConfigInvalid) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated file: error = %v, want invalid with io.ErrUnexpectedEOF", err)
	}
	if !strings.HasPrefix(err.Error(), ErrSourceConfigInvalid.Error()+": hujson: ") {
		t.Fatalf("message changed: %q", err)
	}
	_, err = ParseSourceConfig([]byte(`{"automatic_updates":"yes"}`), DefaultSourceConfigLimits())
	var mismatch *json.UnmarshalTypeError
	if !errors.Is(err, ErrSourceConfigInvalid) || !errors.As(err, &mismatch) {
		t.Fatalf("wrong type: error = %v, want invalid with *json.UnmarshalTypeError", err)
	}
	if want := ErrSourceConfigInvalid.Error() + `: line 1, column 22: "automatic_updates" must be true or false`; err.Error() != want {
		t.Fatalf("message = %q, want %q", err, want)
	}
}
