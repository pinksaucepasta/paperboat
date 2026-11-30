// Package clientcaps holds the product caps that clients (cli, host runtime, recipe and tunnel-route
// validation) enforce locally. The server owns the values (server/internal/limits) and sends them at
// GET /v1/client-caps; a client merges what it received over Default, so an older server that sends
// nothing, a zero field or a value above Default leaves today's built-in value in place. A server can
// lower a cap, never raise it past the built-in safety value.
package clientcaps

import (
	"encoding/json"
	"sync/atomic"
)

// Path is the server endpoint that returns Caps as JSON.
const Path = "/v1/client-caps"

// MaxResponseBytes bounds the response a client reads.
const MaxResponseBytes = 4096

// Caps are the client-enforced product caps.
type Caps struct {
	// Host runtime, per machine.
	MachineTerminals      int `json:"machine_terminals"`
	MachineAttachments    int `json:"machine_attachments"`
	MachinePreviewTargets int `json:"machine_preview_targets"`
	// Recipe.
	RecipeTags     int `json:"recipe_tags"`
	RecipeReach    int `json:"recipe_reach"`
	RecipeVaults   int `json:"recipe_vaults"`
	RecipePreviews int `json:"recipe_previews"`
	RecipeTunnels  int `json:"recipe_tunnels"`
	// Tunnel route rules.
	RouteHeaderRules int `json:"route_header_rules"`
	RouteRedirects   int `json:"route_redirects"`
	// List paging.
	ListDefault int `json:"list_default"`
	ListMax     int `json:"list_max"`
	ListAll     int `json:"list_all"`
}

// Default is the built-in set: the values every client used before the server sent them.
func Default() Caps {
	return Caps{
		MachineTerminals: 256, MachineAttachments: 128, MachinePreviewTargets: 20,
		RecipeTags: 32, RecipeReach: 64, RecipeVaults: 16, RecipePreviews: 16, RecipeTunnels: 16,
		RouteHeaderRules: 8, RouteRedirects: 4,
		ListDefault: 50, ListMax: 200, ListAll: 10000,
	}
}

func pick(got, def int) int {
	if got < 1 || got > def {
		return def
	}
	return got
}

// Merge returns got with every missing, non-positive or above-Default field replaced by Default's.
func Merge(got Caps) Caps {
	d := Default()
	out := Caps{
		MachineTerminals: pick(got.MachineTerminals, d.MachineTerminals), MachineAttachments: pick(got.MachineAttachments, d.MachineAttachments), MachinePreviewTargets: pick(got.MachinePreviewTargets, d.MachinePreviewTargets),
		RecipeTags: pick(got.RecipeTags, d.RecipeTags), RecipeReach: pick(got.RecipeReach, d.RecipeReach), RecipeVaults: pick(got.RecipeVaults, d.RecipeVaults), RecipePreviews: pick(got.RecipePreviews, d.RecipePreviews), RecipeTunnels: pick(got.RecipeTunnels, d.RecipeTunnels),
		RouteHeaderRules: pick(got.RouteHeaderRules, d.RouteHeaderRules), RouteRedirects: pick(got.RouteRedirects, d.RouteRedirects),
		ListMax: pick(got.ListMax, d.ListMax), ListAll: pick(got.ListAll, d.ListAll),
	}
	out.ListDefault = pick(got.ListDefault, d.ListDefault)
	if out.ListDefault > out.ListMax {
		out.ListDefault = out.ListMax
	}
	if out.ListAll < out.ListMax {
		out.ListAll = out.ListMax
	}
	return out
}

// Decode parses a server response and merges it; a malformed or oversized body yields Default.
func Decode(body []byte) Caps {
	var got Caps
	if len(body) > MaxResponseBytes || json.Unmarshal(body, &got) != nil {
		return Default()
	}
	return Merge(got)
}

var current atomic.Pointer[Caps]

// Current is the set this process enforces: Default until Set is called.
func Current() Caps {
	if c := current.Load(); c != nil {
		return *c
	}
	return Default()
}

// Set merges got over Default and makes it Current.
func Set(got Caps) {
	c := Merge(got)
	current.Store(&c)
}

// Reset restores Default (tests).
func Reset() { current.Store(nil) }
