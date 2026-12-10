package updated

import "testing"

func TestControlErrorIncludesCodeAndDiagnostic(t *testing.T) {
	err := (&ControlError{Code: "check_failed", Message: "invalid canonical service target"}).Error()
	if err != "check_failed: invalid canonical service target" {
		t.Fatalf("error=%q", err)
	}
}
