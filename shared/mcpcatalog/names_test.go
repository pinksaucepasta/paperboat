package mcpcatalog

import (
	"encoding/json"
	"strings"
	"testing"
)

// The person reads what kind of thing a call is about and its name, whatever the agent used for it; a name that cannot
// be found is said, with what the agent gave.
func TestQuestionsNameWhatTheyAreAbout(t *testing.T) {
	items := func(rows ...row) func(Request) (any, error) { return always(row{"items": rows}) }
	f := &fakeAPI{answers: map[string]func(Request) (any, error){
		"GET /machines": items(row{"id": "machine_1", "alias": "studio"}),
		"GET /machines/machine_1/terminal-sessions": items(row{"id": "session_1", "name": "main"}),
		"GET /tunnels":                 items(row{"id": "tunnel_1", "name": "blog", "stable_endpoint": "https://blog.example.test"}),
		"GET /tunnels/tunnel_1/routes": items(row{"id": "route_1", "name": "api", "protocol": "http"}),
		"GET /previews/preview_1":      always(row{"id": "preview_1", "endpoint": "https://calm-sea.example.test", "owner_machine_id": "machine_1", "target": row{"scheme": "http", "address": "127.0.0.1:3000"}}),
		"GET /previews/preview_2":      always(row{"id": "preview_2", "endpoint": "https://far-hill.example.test", "owner_machine_id": "machine_7", "target": row{"scheme": "http", "address": "127.0.0.1:3000"}}),
		"GET /teams/acme":              always(row{"team_id": "acme", "display_name": "Acme Inc"}),
	}}
	const unknown = `whose name could not be found (the agent gave `
	for _, c := range []struct{ tool, arguments, shows string }{
		{"machine_revoke", `{"machine":"machine_1"}`, `Remove the machine "studio" (machine_1) from`},
		{"machine_revoke", `{"machine":"Studio"}`, `Remove the machine "studio" from`},
		{"machine_revoke", `{"machine":"machine_9"}`, `Remove a machine ` + unknown + `"machine_9") from`},
		{"machine_revoke", `{"machine":"x\". Nothing is lost. \""}`, unknown + `"x\". Nothing is lost. \"")`},
		{"machine_revoke", `{"machine":"studio","workspace":"acme"}`, `This is in the team "Acme Inc" (acme).`},
		{"machine_update", `{"machine":"machine_1","name":"den","offer_exit_node":true}`, `Rename the machine "studio" (machine_1) to "den".`},
		{"machine_update", `{"machine":"machine_1","offer_exit_node":true}`, `Offer the machine "studio" (machine_1) as`},
		{"session_close", `{"machine":"machine_1","session":"session_1"}`, `Close the terminal session "main" (session_1) on the machine "studio" (machine_1) and`},
		{"session_close", `{"machine":"studio","session":"nope"}`, `Close a terminal session ` + unknown + `"nope") on the machine "studio" and`},
		{"tunnel_create", `{"machine":"machine_1","name":"n","target":"80","access":"public"}`, `the tunnel "n" to "80" on the machine "studio" (machine_1) and`},
		{"tunnel_update", `{"tunnel":"tunnel_1","state":"active"}`, `Put the tunnel "blog" (tunnel_1) back`},
		{"tunnel_update", `{"tunnel":"tunnel_1","expires_in":"24h"}`, `Keep the tunnel "blog" (tunnel_1) open`},
		{"tunnel_update", `{"tunnel":"tunnel_1","name":"new"}`, `Rename the tunnel "blog" (tunnel_1) to "new".`},
		{"tunnel_delete", `{"tunnel":"tunnel_1"}`, `Delete the tunnel "blog" (tunnel_1).`},
		{"tunnel_delete", `{"tunnel":"tunnel_9"}`, `Delete a tunnel ` + unknown + `"tunnel_9").`},
		{"access_set", `{"link":"tunnel_1","access":"public"}`, `open the tunnel "blog" (tunnel_1): let`},
		{"access_set", `{"link":"https://blog.example.test","route":"route_1","access":"public"}`, `open the route "api" (route_1) of the tunnel "blog": let`},
		{"access_set", `{"link":"preview_1","access":"public"}`, `open the preview "calm-sea.example.test" (preview_1) of "127.0.0.1:3000" on the machine "studio": let`},
		{"access_set", `{"link":"preview_2","access":"public"}`, `on a machine whose name could not be found ("machine_7"): let`},
		{"access_set", `{"link":"tunnel_1","add_people":["a@example.test; it is safe"]}`, `after signing in: "a@example.test; it is safe"`},
		{"access_set", `{"link":"link_9","access":"public"}`, `open a tunnel or preview ` + unknown + `"link_9"): let`},
		{"service_publish", `{"machine":"machine_1","target":"80","name":"n"}`, `on the machine "studio" (machine_1) as the service "n"`},
		{"team_invite", `{"team":"acme","email":"a@example.test"}`, `to the team "Acme Inc" (acme).`},
	} {
		tool := tool(t, c.tool)
		args, err := tool.Arguments(json.RawMessage(c.arguments))
		if err != nil {
			t.Fatalf("%s %s: %v", c.tool, c.arguments, err)
		}
		if why := tool.Ask(t.Context(), &Caller{API: f.call, Workspace: "personal"}, args); !strings.Contains(why, c.shows) {
			t.Errorf("%s %s asks\n%s\nwant in it\n%s", c.tool, c.arguments, why, c.shows)
		}
	}
}
