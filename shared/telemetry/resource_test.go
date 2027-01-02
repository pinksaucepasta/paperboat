package telemetry

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

func TestSafeMetadataCopiesAndRefusesSecrets(t *testing.T) {
	metadata := map[string]any{"generation": int64(3), "nested": map[string]any{"note": "safe"}}
	copied, err := SafeMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	metadata["generation"] = "changed"
	if copied["generation"] != int64(3) {
		t.Fatalf("metadata was not copied: %#v", copied)
	}
	for _, key := range []string{"access_token", "Authorization"} {
		if _, err := SafeMetadata(map[string]any{key: "secret"}); errorCodeOf(err) != safe.ErrorInvalidString {
			t.Errorf("SafeMetadata(%s) error = %v", key, err)
		}
	}
}

func TestValidEventType(t *testing.T) {
	if !ValidEventType("operation.completed") || ValidEventType("operation-completed") {
		t.Fatal("event types are dotted words, without hyphens")
	}
}
