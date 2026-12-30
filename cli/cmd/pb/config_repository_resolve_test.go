package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A recipe's config repository may be the short name; `pb config sync apply --repository` must find it, and only by name.
func TestNamedConfigRepositoryAcceptsShortName(t *testing.T) {
	items := []api.ConfigRepository{
		{ID: "cfg_1", DisplayName: "owner/paperboat-config", ExternalRef: "/srv/config.git"},
		{ID: "cfg_2", DisplayName: "owner/other"},
	}
	got, err := namedConfigRepository(items, "paperboat-config")
	if err != nil || got.ID != "cfg_1" {
		t.Fatalf("short name: %v %v", got.ID, err)
	}
	for _, other := range []string{"cfg_1", "/srv/config.git"} {
		if got, err := namedConfigRepository(items, other); err == nil {
			t.Errorf("%q, not a name, found %q", other, got.ID)
		}
	}
	items = append(items, api.ConfigRepository{ID: "cfg_3", DisplayName: "elsewhere/paperboat-config"})
	if _, err := namedConfigRepository(items, "paperboat-config"); err == nil {
		t.Fatal("two repositories share the short name; want ambiguous")
	}
	if got, err := namedConfigRepository(items, "owner/paperboat-config"); err != nil || got.ID != "cfg_1" {
		t.Fatalf("full name: %v %v", got.ID, err)
	}
}

// A config sync file names a repository by its name only, one's own before one a team's policy gave the machine.
func TestConfigRepositoryTargetIsAName(t *testing.T) {
	items := []api.ConfigRepository{
		{ID: "cfg_team", DisplayName: "acme/dotfiles", TeamID: "acme"},
		{ID: "cfg_mine", DisplayName: "me/dotfiles", ExternalRef: "https://git.example.test/me/dotfiles.git"},
	}
	for name, want := range map[string]string{"dotfiles": "cfg_mine", "me/dotfiles": "cfg_mine", "acme/dotfiles": "cfg_team", "#cfg_team": "cfg_team"} {
		if got, err := configRepositoryTarget(items, name); err != nil || got.ID != want {
			t.Errorf("%s: %q %v", name, got.ID, err)
		}
	}
	for _, name := range []string{"cfg_mine", "https://git.example.test/me/dotfiles.git", "#gone", "other"} {
		if got, err := configRepositoryTarget(items, name); err == nil {
			t.Errorf("%s named %q", name, got.ID)
		}
	}
	if _, err := namedConfigRepository(append(items, api.ConfigRepository{ID: "cfg_2", DisplayName: "else/dotfiles"}), "dotfiles"); err == nil || !strings.Contains(err.Error(), "whole name") {
		t.Errorf("two repositories of that name: %v", err)
	}
}
