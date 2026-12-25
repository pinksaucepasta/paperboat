package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A read woken by a tunnel change sends the cursor of the held answer and gets only the routes that changed: they are
// merged into the held set and a changed route that is not there is gone. The next read no change woke is a whole one.
func TestHTTPClientWokenRouteReadMergesOnlyTheChangedRoutes(t *testing.T) {
	route := func(id string, generation int) string {
		return fmt.Sprintf(`{"assignment_id":"assignment_%s","route_id":"%s","kind":"tunnel_http_wss","config_generation":%d}`, id, id, generation)
	}
	var sent []string
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		var in struct {
			Version string `json:"version"`
			Since   string `json:"since"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		sent = append(sent, in.Version+"/"+in.Since)
		if in.Since == "c1" {
			return response(http.StatusOK, `{"complete":true,"version":"v2","changed_cursor":"c2","changed_route_ids":["route_2","route_3"],"routes":[`+route("route_2", 2)+`]}`), nil
		}
		return response(http.StatusOK, `{"complete":true,"version":"v1","changed_cursor":"c1","routes":[`+route("route_1", 1)+","+route("route_2", 1)+","+route("route_3", 1)+`]}`), nil
	})
	client.routesGap = time.Hour
	read := func() string {
		t.Helper()
		snapshot, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1")
		if err != nil || !snapshot.Complete || !snapshot.Canonical {
			t.Fatalf("read: %+v, %v", snapshot, err)
		}
		var out []string
		for _, r := range snapshot.Routes {
			out = append(out, fmt.Sprintf("%s:%d", r.RouteID, r.ConfigGeneration))
		}
		return strings.Join(out, " ")
	}
	if got := read(); got != "route_1:1 route_2:1 route_3:1" {
		t.Fatalf("whole read = %q", got)
	}
	client.RoutesChanged()
	if got := read(); got != "route_1:1 route_2:2" {
		t.Fatalf("woken read = %q, want the changed route merged and the removed one gone", got)
	}
	if got := read(); got != "route_1:1 route_2:1 route_3:1" {
		t.Fatalf("next read = %q, want the whole set", got)
	}
	if got := strings.Join(sent, " "); got != "/ v1/c1 /" {
		t.Fatalf("version/since sent = %q", got)
	}
}
