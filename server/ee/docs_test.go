package ee

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/ee/settings"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The settings reference page of the documentation names every setting the server reads from the settings file.
func TestTheDocsPageListsEveryServerSetting(t *testing.T) {
	page, err := os.ReadFile("../../docs/site/self-hosting/settings.mdx")
	if os.IsNotExist(err) {
		t.Skip("no documentation in this copy")
	}
	if err != nil {
		t.Fatal(err)
	}
	names, err := config.Names(settings.New())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(names.Plain, names.Secrets...) {
		if !slices.Contains(installation.SetByPbh, name) && !strings.Contains(string(page), "`"+name+"`") {
			t.Errorf("the settings reference lacks %s", name)
		}
	}
}
