package companies

import (
	"os"
	"strings"
	"testing"
)

// The documentation page names every company and every setting it asks for.
func TestTheDocsPageListsEveryCompany(t *testing.T) {
	page, err := os.ReadFile("../../../docs/site/self-hosting/dns-providers.mdx")
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for _, line := range strings.Split(string(page), "\n") {
		if cells := strings.Split(line, " | "); len(cells) == 3 {
			rows[strings.Trim(cells[1], "`")] = line
		}
	}
	for _, c := range All() {
		row := rows[c.Name]
		if !strings.Contains(row, c.Label) {
			t.Errorf("the DNS providers page has no row for %s (%s)", c.Name, c.Label)
			continue
		}
		for _, f := range c.Fields {
			name := "PAPERBOAT_DNS_" + strings.ToUpper(f.Name)
			if f.File {
				name += "_FILE"
			}
			if !strings.Contains(row, "`"+name+"`") {
				t.Errorf("the row of %s lacks %s", c.Name, name)
			}
		}
	}
}
