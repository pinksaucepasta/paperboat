package lanroute

import (
	"maps"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A kept name belongs to the machine that published it last, and to none once two machines share it.
func TestOfflineNamesTheNewestOwnerAndNoSharedName(t *testing.T) {
	short := func(m api.MachineServicesMachine) []string { return []string{"wiki"} }
	a, b := api.UserMachine{ID: "a", Alias: "alpha", Online: true}, api.UserMachine{ID: "b", Alias: "beta", Online: true}
	owner := map[string]string{"alpha": "a", "beta": "b"}
	listed := Listed{}
	observe := func(shared map[string]bool, selected ...api.MachineServicesMachine) map[string]string {
		_, away := Offline(listed, []api.UserMachine{b, a}, selected, short, owner, shared, "", "example.test")
		return away
	}
	observe(nil, api.MachineServicesMachine{MachineID: "a", Alias: "alpha"})
	a.Online = false
	observe(nil, api.MachineServicesMachine{MachineID: "b", Alias: "beta"}) // b takes the name over
	b.Online = false
	if away := observe(nil); !maps.Equal(away, map[string]string{"wiki.example.test": "beta"}) {
		t.Errorf("away = %v, want the newest owner", away)
	}
	if away := observe(map[string]bool{"wiki": true}); len(away) != 0 {
		t.Errorf("a name two machines share = %v", away)
	}
}
