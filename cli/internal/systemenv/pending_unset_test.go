package systemenv

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// failingUnset refuses the next fails Unset calls, then records every unset name.
type failingUnset struct {
	fakeManager
	fails int
}

func (m *failingUnset) Unset(ctx context.Context, names []string) error {
	if m.fails > 0 {
		m.fails--
		return errManagerSlow
	}
	return m.fakeManager.Unset(ctx, names)
}

const pendingSecret = "s3cret-value"

// recordHoldsNamesOnly checks the record after a failed unset: it lists names, never a value, and pb
// serves no value from it.
func recordHoldsNamesOnly(t *testing.T, e Env, names string) {
	t.Helper()
	data, err := os.ReadFile(e.RecordPath())
	if err != nil {
		t.Fatalf("record gone after a failed unset: %v", err)
	}
	if strings.Contains(string(data), pendingSecret) || len(e.Values()) != 0 {
		t.Fatalf("record kept a value: %s %v", data, e.Values())
	}
	record, err := e.ReadRecord()
	if err != nil || strings.Join(record.PendingUnset, ",") != names {
		t.Fatalf("pending %v %v", record.PendingUnset, err)
	}
}

func TestRemoveRetriesAnUnsetTheManagerRefused(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"API_KEY": pendingSecret, "B": "2"}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Remove(m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("remove %v", err)
	}
	recordHoldsNamesOnly(t, e, "API_KEY,B")
	if _, err := e.Remove(m); err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.unset, ",") != "API_KEY,B" {
		t.Fatalf("unset %v", m.unset)
	}
	if left := e.Leftovers(); len(left) != 0 {
		t.Fatalf("leftovers %v", left)
	}
}

func TestDeclineRetriesAnUnsetTheManagerRefused(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"API_KEY": pendingSecret}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Decline(m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("decline %v", err)
	}
	recordHoldsNamesOnly(t, e, "API_KEY")
	if record, _ := e.ReadRecord(); len(record.Values) != 0 || len(record.Files) != 0 {
		t.Fatalf("a pending record is not a declined one: %+v", record)
	}
	if _, err := e.Decline(m); err != nil {
		t.Fatal(err)
	}
	record, err := e.ReadRecord()
	if err != nil || len(record.PendingUnset) != 0 || len(record.Values) != 0 || strings.Join(m.unset, ",") != "API_KEY" {
		t.Fatalf("record %+v %v unset %v", record, err, m.unset)
	}
}

func TestInstallRetriesAnUnsetTheManagerRefused(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"A": "1", "OLD": "x"}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Install(map[string]string{"A": "1"}, m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("install %v", err)
	}
	if record, _ := e.ReadRecord(); strings.Join(record.PendingUnset, ",") != "OLD" {
		t.Fatalf("pending %v", record.PendingUnset)
	}
	if _, err := e.Install(map[string]string{"A": "1"}, m); err != nil {
		t.Fatal(err)
	}
	record, err := e.ReadRecord()
	if err != nil || len(record.PendingUnset) != 0 || strings.Join(m.unset, ",") != "OLD" {
		t.Fatalf("record %+v %v unset %v", record, err, m.unset)
	}
}
