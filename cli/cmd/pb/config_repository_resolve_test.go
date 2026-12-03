package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A recipe's [config] repository may be the short name; `pb config sync apply --repository` must find it.
func TestResolveConfigRepositoryAcceptsShortName(t *testing.T) {
	items := []api.ConfigRepository{
		{ID: "cfg_1", DisplayName: "owner/paperboat-config"},
		{ID: "cfg_2", DisplayName: "owner/other"},
	}
	got, err := resolveConfigRepository(items, "paperboat-config")
	if err != nil || got.ID != "cfg_1" {
		t.Fatalf("short name: %v %v", got.ID, err)
	}
	items = append(items, api.ConfigRepository{ID: "cfg_3", DisplayName: "elsewhere/paperboat-config"})
	if _, err := resolveConfigRepository(items, "paperboat-config"); err == nil {
		t.Fatal("two repositories share the short name; want ambiguous")
	}
	if got, err := resolveConfigRepository(items, "owner/paperboat-config"); err != nil || got.ID != "cfg_1" {
		t.Fatalf("full name: %v %v", got.ID, err)
	}
}
