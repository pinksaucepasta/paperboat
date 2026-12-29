package main

import (
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// pb doctor passes when the machine guard can add a managed SSH source address, and warns with the fix and what happens
// meanwhile when no guard answers (every user shares 127.0.0.1's sshd penalties) or it cannot add one (SSH fails).
func TestDoctorWarnsWhenManagedSSHSourceAddressesCannotBeAdded(t *testing.T) {
	if check := doctorSSHSourcesCheck(nil, nil); check.Status != doctorpkg.StatusPass || check.Recovery != "" {
		t.Fatalf("working guard: %+v", check)
	}
	for want, check := range map[string]doctorpkg.Check{
		"shares 127.0.0.1": doctorSSHSourcesCheck(errors.New("no socket"), nil),
		"ifconfig failed":  doctorSSHSourcesCheck(nil, errors.New("ifconfig failed")),
	} {
		if check.Status != doctorpkg.StatusWarning || check.Code != "managed_ssh_sources" || !strings.Contains(check.Summary, want) || !strings.Contains(check.Recovery, "pb daemon restart") {
			t.Fatalf("%s: %+v", want, check)
		}
	}
}
