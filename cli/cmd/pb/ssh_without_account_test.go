package main

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestSSHNamesAUserIDWithoutAnAccount(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no numeric user ids")
	}
	if err := refuseSSHWithoutAccount(1987654321); err == nil || !strings.Contains(err.Error(), "pb connect") {
		t.Fatalf("a uid without an account: %v", err)
	}
	if err := refuseSSHWithoutAccount(os.Geteuid()); err != nil {
		t.Fatalf("this test's own account: %v", err)
	}
}
