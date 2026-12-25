package audit

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// PLAN F19-15: server/docs/teams-business.md names exactly the events a customer's log can hold.
func TestEventCatalogDocumented(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "teams-business.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(doc), "<!-- event-catalog:start -->")
	section, _, found := strings.Cut(section, "<!-- event-catalog:end -->")
	if !found {
		t.Fatal("teams-business.md has no event-catalog section")
	}
	documented := regexp.MustCompile("`([a-z_]+\\.[a-z_]+)`").FindAllStringSubmatch(section, -1)
	names := map[string]bool{}
	for _, m := range documented {
		names[m[1]] = true
		if kind, ok := catalog[m[1]]; !ok || kind.Area == Operators {
			t.Errorf("documented but not in a customer's log: %s", m[1])
		}
	}
	for eventType, kind := range catalog {
		if kind.Area != Operators && !names[eventType] {
			t.Errorf("not documented: %s", eventType)
		}
	}
}

// Every name is one thing, a dot and what happened to it.
var eventName = regexp.MustCompile(`^[a-z]+(_[a-z]+)*\.[a-z]+(_[a-z]+)*$`)

// literalEventType is an event type written as a literal: EventType: "x", eventType := "x", event = "x" or a constant named
// *Event. sqlAuditInsert finds the ones raw INSERTs write; what the database's functions write is read from the database
// (TestDatabaseFunctionsWriteKnownEvents).
var (
	literalEventType = regexp.MustCompile(`(?:EventType:\s*|eventType\s*:?=\s*|event\s*:?=\s*|[A-Za-z]*Event\s*=\s*)"([a-z_]+\.[a-z_.-]+)"`)
	sqlAuditInsert   = regexp.MustCompile(`(?is)insert into (?:paperboat\.)?audit_events.*?(?:;|\x60)`)
	sqlEventType     = regexp.MustCompile(`'([a-z_]+\.[a-z_.-]+)'`)
	quoted           = regexp.MustCompile("[\"'`]([a-z_]+\\.[a-z_]+)[\"'`]")
)

// TestCatalogMatchesSource: every event type the server writes is in the catalog, and every one in the catalog is written.
func TestCatalogMatchesSource(t *testing.T) {
	named := map[string]bool{}
	err := filepath.WalkDir("../..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "dbsqlc") || strings.Contains(path, "perf") || filepath.Base(path) == "catalog.go" {
			return err
		}
		isGo := strings.HasSuffix(path, ".go")
		if !isGo && !strings.HasSuffix(path, ".sql") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range quoted.FindAllStringSubmatch(string(raw), -1) {
			named[m[1]] = true
		}
		if !isGo {
			return nil
		}
		found := literalEventType.FindAllStringSubmatch(string(raw), -1)
		for _, insert := range sqlAuditInsert.FindAllString(string(raw), -1) {
			found = append(found, sqlEventType.FindAllStringSubmatch(insert, -1)...)
		}
		for _, m := range found {
			if !strings.HasSuffix(m[1], ".") && !strings.HasSuffix(m[1], "_") && !Known(m[1]) {
				t.Errorf("missing from catalog.go: %s (%s)", m[1], path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for eventType := range catalog {
		if !eventName.MatchString(eventType) {
			t.Errorf("not <thing>.<what happened>: %s", eventType)
		}
		if !named[eventType] && !slices.Contains(composed, eventType) {
			t.Errorf("nothing writes %s", eventType)
		}
	}
}

// composed are the events whose writers put the name together, so no literal names them.
var composed = strings.Fields(`config.lease_acquired config.lease_busy config.lease_lost config.lease_released config.lease_renewed
	device_sign_in.approved device_sign_in.denied domain.added file.requested file.answered file.canceled file.received file.completed
	policy.updated policy.restored policy.rewritten recording.started recording.stopped recording.deleted tunnel.deleted tunnel.owner_lost`)

func TestCatalogAreasAndDescribe(t *testing.T) {
	for eventType, kind := range catalog {
		if kind.Area == "other" || kind.Area != Operators && !slices.Contains(Areas, kind.Area) || kind.Phrase == "" {
			t.Fatalf("%s: %+v", eventType, kind)
		}
	}
	if got := Describe("machine.shared"); got != (Kind{Area: "machines", Phrase: "shared a machine with the team"}) {
		t.Fatalf("Describe = %+v", got)
	}
	if got := Describe("legacy.old_thing"); got != (Kind{Area: "other", Phrase: "legacy old thing"}) {
		t.Fatalf("unknown Describe = %+v", got)
	}
	if !slices.Contains(TypesIn("account"), "user.signed_in") || slices.Contains(TypesIn("account"), "team.created") || len(TypesIn("other")) != len(catalog) {
		t.Fatal("TypesIn lost its area")
	}
}

func TestWriterRefusesUnknownTypeUnderTest(t *testing.T) {
	if err := write(t.Context(), nil, Event{EventType: "legacy.old_thing"}); err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("unknown type accepted: %v", err)
	}
}
