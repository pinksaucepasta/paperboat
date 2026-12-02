package schemagen

import (
	"encoding/json"
	"testing"
)

// Release adds the release's $id and changes nothing else.
func TestReleaseStampsTheID(t *testing.T) {
	generated, err := Generate(struct {
		Name string `json:"name" doc:"A name."`
	}{}, Options{Title: "Paperboat test file", Description: "A test file."})
	if err != nil {
		t.Fatal(err)
	}
	stamped, err := Release(generated, "test", "2026.12.2.1")
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	if json.Unmarshal(generated, &before) != nil || json.Unmarshal(stamped, &after) != nil {
		t.Fatal("not JSON")
	}
	if after["$id"] != "urn:paperboat:schema:test:2026.12.2.1" || after["$id"] != ReleaseID("test", "2026.12.2.1") {
		t.Fatalf("$id is %v", after["$id"])
	}
	delete(after, "$id")
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if string(a) != string(b) {
		t.Fatalf("Release changed more than $id:\n%s\n%s", a, b)
	}
}
