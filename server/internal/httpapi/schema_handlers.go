package httpapi

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
	"github.com/pinksaucepasta/paperboat/shared/schemagen"
)

// fileSchemas are the files people write, by the name `pb <name> schema` prints them under: the embedded
// schemas themselves, which tests keep equal to the types the server and pb decode the files into.
var fileSchemas = map[string][]byte{
	"policy":      policy.Schema,
	"recipe":      recipe.Schema,
	"config-sync": configsync.Schema,
}

// fileSchema serves one file's JSON Schema to anyone: it is the link a user gives an agent or an editor, which
// have no session. Plain JSON, because fetchers refuse or download application/schema+json.
func fileSchema(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	source, ok := fileSchemas[name]
	if !ok {
		writeError(w, r, http.StatusNotFound, "not_found", "There is no such schema. Use policy, recipe or config-sync.")
		return
	}
	schema, err := schemagen.Release(source, name, buildinfo.Version)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "The schema is unavailable right now. Try again in a moment.", err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(schema)
}
