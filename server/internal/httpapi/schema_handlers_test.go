package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/schemagen"
)

// The console gives these links to agents: they answer without a session, and with the validators' own schema.
func TestFileSchemasArePublic(t *testing.T) {
	router := NewRouter(Options{})
	get := func(name string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/schemas/"+name, nil))
		return rec
	}
	for name, source := range fileSchemas {
		rec := get(name)
		want, err := schemagen.Release(source, name, buildinfo.Version)
		if err != nil || rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
			t.Fatalf("%s: %d, %v", name, rec.Code, err)
		}
		var schema map[string]any
		if json.Unmarshal(rec.Body.Bytes(), &schema) != nil || schema["$schema"] == nil || schema["$id"] != schemagen.ReleaseID(name, buildinfo.Version) {
			t.Fatalf("%s is not this release's JSON Schema document", name)
		}
	}
	if rec := get("nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown schema answered %d", rec.Code)
	}
}
