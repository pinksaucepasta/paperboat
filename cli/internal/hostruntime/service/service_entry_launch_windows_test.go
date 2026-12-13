//go:build windows

package service

import (
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func TestNewServiceLogIsProtected(t *testing.T) {
	log := filepath.Join(t.TempDir(), "owner.log")
	handle, err := openServiceLog(log)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if !windowssecurity.ProtectedDACLMatches(log, serviceLogSecurity) {
		t.Fatal("a new service log must be readable by SYSTEM and Administrators only")
	}
}
