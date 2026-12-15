package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func TestResolvePhoneByIDOrUniqueLabel(t *testing.T) {
	phones := []api.Phone{{ID: "cli_1", Label: "Pixel 9"}, {ID: "cli_2", Label: "Work phone"}, {ID: "cli_3", Label: "work phone"}}
	if phone, err := resolvePhoneIn(phones, "pixel 9"); err != nil || phone.ID != "cli_1" {
		t.Fatalf("label = %+v, %v", phone, err)
	}
	if phone, err := resolvePhoneIn(phones, "cli_3"); err != nil || phone.ID != "cli_3" {
		t.Fatalf("id = %+v, %v", phone, err)
	}
	if _, err := resolvePhoneIn(phones, "Work Phone"); err == nil || errors.Is(err, errPhoneNotFound) {
		t.Fatalf("two phones with one label must ask for an id, got %v", err)
	}
	if _, err := resolvePhoneIn(phones, "homelab"); !errors.Is(err, errPhoneNotFound) {
		t.Fatalf("unknown name = %v, want errPhoneNotFound", err)
	}
	if err := phoneOffline("Pixel 9"); err.Error() != "Pixel 9 is offline; open Paperboat on it, then send again" {
		t.Fatalf("offline message = %q", err)
	}
}
