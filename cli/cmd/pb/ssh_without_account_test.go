package main

import (
	"os"
	"strings"
	"testing"
)

func TestSSHNamesAUserIDWithoutAnAccount(t *testing.T) {
	if err := refuseSSHWithoutAccount(1987654321); err == nil || !strings.Contains(err.Error(), "pb connect") {
		t.Fatalf("a uid without an account: %v", err)
	}
	if err := refuseSSHWithoutAccount(os.Geteuid()); err != nil {
		t.Fatalf("this test's own account: %v", err)
	}
}
