package main

import (
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// pb doctor passes when the machine guard gives a connection its managed SSH source address, and warns with the fix and what happens
// meanwhile when no guard answers (every user shares 127.0.0.1's sshd penalties) or it fails to (SSH fails).
func TestDoctorWarnsWhenManagedSSHSourceAddressesDoNotWork(t *testing.T) {
	if check := doctorSSHSourcesCheck(true, nil); check.Status != doctorpkg.StatusPass || check.Recovery != "" {
		t.Fatalf("working guard: %+v", check)
	}
	for want, check := range map[string]doctorpkg.Check{
		"shares 127.0.0.1": doctorSSHSourcesCheck(false, nil),
		"pfctl failed":     doctorSSHSourcesCheck(true, errors.New("pfctl failed")),
	} {
		if check.Status != doctorpkg.StatusWarning || check.Code != "managed_ssh_sources" || !strings.Contains(check.Summary, want) || !strings.Contains(check.Recovery, "pb daemon restart") {
			t.Fatalf("%s: %+v", want, check)
		}
	}
}
