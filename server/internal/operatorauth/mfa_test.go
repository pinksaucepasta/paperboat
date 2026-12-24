package operatorauth

import "testing"

func TestEnrollmentNeedsAnEncryptionKey(t *testing.T) {
	if _, err := (&Service{}).EnrollStart(t.Context(), "t", "c"); err != ErrMFAUnavailable {
		t.Fatalf("err=%v", err)
	}
}
