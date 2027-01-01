package database

import (
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The settings reference page of the documentation names every setting of a backup place.
func TestTheDocsPageListsEveryBackupSetting(t *testing.T) {
	page, err := os.ReadFile("../../../docs/site/self-hosting/settings.mdx")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range PlaceFields {
		if name := installation.BackupToPrefix + f.Name; !strings.Contains(string(page), "`"+name+"`") {
			t.Errorf("the settings reference lacks %s", name)
		}
	}
}
