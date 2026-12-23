package audit

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// PLAN F19-15: the event catalog in server/docs/teams-business.md names exactly the namespaces the
// server writes. A namespace is the part of an event type before its first dot; event types are
// found where code names them (EventType: "ns.x", "ns." + verb, or a constant/variable named
// *Event / eventType).
var eventTypeSource = regexp.MustCompile(`(EventType|eventType|[A-Za-z]+Event)\s*(:=|=|:)\s*"([a-z_]+)\.`)

// notAuditEvents are strings that match the pattern but are not audit event types.
var notAuditEvents = map[string]string{
	"customer": "Stripe webhook event names",
	"policy":   `the verb part of "personal." / "team." policy events`,
}

func TestEventCatalogDocumented(t *testing.T) {
	inCode := map[string]string{}
	err := filepath.WalkDir("../..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "dbsqlc") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range eventTypeSource.FindAllStringSubmatch(string(raw), -1) {
			if _, skip := notAuditEvents[m[3]]; !skip {
				inCode[m[3]] = path
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "teams-business.md"))
	if err != nil {
		t.Fatal(err)
	}
	section := string(doc)
	start, end := strings.Index(section, "<!-- event-catalog:start -->"), strings.Index(section, "<!-- event-catalog:end -->")
	if start < 0 || end < start {
		t.Fatal("teams-business.md has no event-catalog section")
	}
	documented := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\|").FindAllStringSubmatch(section[start:end], -1) {
		documented[m[1]] = true
	}
	var missing, unused []string
	for ns, path := range inCode {
		if !documented[ns] {
			missing = append(missing, ns+" ("+path+")")
		}
	}
	for ns := range documented {
		if _, ok := inCode[ns]; !ok {
			unused = append(unused, ns)
		}
	}
	slices.Sort(missing)
	slices.Sort(unused)
	if len(missing) > 0 || len(unused) > 0 {
		t.Fatalf("event catalog differs from the code:\nwritten but not documented: %v\ndocumented but never written: %v", missing, unused)
	}
}

// Event types written as literals: EventType: "x", eventType := "x", event = "x" or a constant named *Event. A
// literal ending in "." or "_" is a family prefix ("team." + action); its members are listed in the catalog by hand
// and checked by audit.Writer under test.
var literalEventType = regexp.MustCompile(`(?:EventType:\s*|eventType\s*:?=\s*|event\s*:?=\s*|[A-Za-z]*Event\s*=\s*)"([a-z_]+\.[a-z_.-]+)"`)

// operatorinfra writes "operator.infrastructure." + the kind its mutate call names (exact kinds only; "region." + action is a family).
var infraMutateKind = regexp.MustCompile(`s\.mutate\(ctx, actor, key, "([a-z_-]+\.[a-z_-]+)"`)

// SQL writers: string literals inside INSERT INTO audit_events statements (migrations' trigger functions, queries
// and raw INSERTs in Go).
var (
	sqlAuditInsert = regexp.MustCompile(`(?is)insert into (?:paperboat\.)?audit_events.*?(?:;|\x60)`)
	sqlEventType   = regexp.MustCompile(`'([a-z_]+\.[a-z_.-]+)'`)
)

// TestCatalogCoversSource: every event type the server names as a literal, in Go or SQL, has an area and a phrase.
func TestCatalogCoversSource(t *testing.T) {
	var missing []string
	err := filepath.WalkDir("../..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "dbsqlc") || strings.Contains(path, "perf") {
			return err
		}
		isGo, isSQL := strings.HasSuffix(path, ".go"), strings.HasSuffix(path, ".sql")
		if !isGo && !isSQL {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var found []string
		if isGo {
			for _, m := range literalEventType.FindAllStringSubmatch(string(raw), -1) {
				found = append(found, m[1])
			}
		}
		if isGo {
			for _, m := range infraMutateKind.FindAllStringSubmatch(string(raw), -1) {
				found = append(found, "operator.infrastructure."+m[1])
			}
		}
		for _, insert := range sqlAuditInsert.FindAllString(string(raw), -1) {
			for _, m := range sqlEventType.FindAllStringSubmatch(insert, -1) {
				found = append(found, m[1])
			}
		}
		for _, eventType := range found {
			if !strings.HasSuffix(eventType, ".") && !strings.HasSuffix(eventType, "_") && !Known(eventType) {
				missing = append(missing, eventType+" ("+path+")")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		t.Fatalf("event types missing from catalog.go: %v", missing)
	}
}

func TestCatalogAreasAndDescribe(t *testing.T) {
	for eventType, kind := range catalog {
		if kind.Area == "other" || !slices.Contains(Areas, kind.Area) || kind.Phrase == "" {
			t.Fatalf("%s: %+v", eventType, kind)
		}
	}
	if got := Describe("team.machine_share"); got != (Kind{Area: "machines", Phrase: "shared a machine with the team"}) {
		t.Fatalf("Describe = %+v", got)
	}
	if got := Describe("legacy.old_thing"); got != (Kind{Area: "other", Phrase: "legacy old thing"}) {
		t.Fatalf("unknown Describe = %+v", got)
	}
	if !slices.Contains(TypesIn("account"), "auth.login") || slices.Contains(TypesIn("account"), "team.create") || len(TypesIn("other")) != len(catalog) {
		t.Fatal("TypesIn lost its area")
	}
}

func TestWriterRefusesUnknownTypeUnderTest(t *testing.T) {
	if err := write(t.Context(), nil, Event{EventType: "legacy.old_thing"}); err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("unknown type accepted: %v", err)
	}
}
