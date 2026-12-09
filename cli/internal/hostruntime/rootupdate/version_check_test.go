package rootupdate

import "testing"

// pb's own `--version --json` answer is an envelope; the bare {"version":…} shape is not what any pb prints.
func TestParseVersionAnswerReadsPbsEnvelope(t *testing.T) {
	good := `{"schema_version":"1.0","ok":true,"data":{"command":"pb","version":"2026.12.10.1"}}` + "\n"
	if got, err := parseVersionAnswer([]byte(good)); err != nil || got != "2026.12.10.1" {
		t.Fatalf("got %q, %v", got, err)
	}
	for name, bad := range map[string]string{
		"bare version":  `{"version":"2026.12.10.1"}`,
		"not ok":        `{"schema_version":"1.0","ok":false,"data":{"command":"pb","version":"2026.12.10.1"}}`,
		"other command": `{"schema_version":"1.0","ok":true,"data":{"command":"x","version":"2026.12.10.1"}}`,
		"other schema":  `{"schema_version":"2.0","ok":true,"data":{"command":"pb","version":"2026.12.10.1"}}`,
		"no version":    `{"schema_version":"1.0","ok":true,"data":{"command":"pb"}}`,
		"unsafe label":  `{"schema_version":"1.0","ok":true,"data":{"command":"pb","version":"../etc/passwd"}}`,
		"not json":      `pb 2026.12.10.1`,
	} {
		if got, err := parseVersionAnswer([]byte(bad)); err == nil {
			t.Errorf("%s: accepted as %q", name, got)
		}
	}
}
