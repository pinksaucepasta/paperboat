package daemoncmd

import (
	"errors"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// The server does not list an offline machine: its host's name stays a host's and says why it is refused.
func TestAnOfflineMachinesHostKeepsItsName(t *testing.T) {
	router := lanroute.NewRouter(nil)
	state := t.TempDir()
	observe, _ := feedLANRoutes(state, router)
	lab := api.UserMachine{ID: "m_1", Alias: "lab", Online: true}
	listing := []api.MachineServicesMachine{{MachineID: "m_1", Alias: "lab", LANServices: []api.LANService{
		{ID: "svc_nas", Kind: wire.KindHost, Target: "192.168.1.10", Names: []string{"nas", "nas.lab"}},
	}, TopLevelNames: []api.PortName{{Name: "wiki", Port: 8000}}}}
	names := daemonrpc.MachineNames{Owner: map[string]string{"lab": "m_1"}}
	observe([]api.UserMachine{lab}, listing, names, "example.test")

	lab.Online = false
	observe([]api.UserMachine{lab}, nil, names, "example.test")
	if router.Offline("wiki.example.test") == nil {
		t.Error("an app the offline machine published does not say offline")
	}
	if _, err := router.Resolve("nas.example.test", 22); !errors.Is(err, lanroute.ErrOffline) || !slices.Equal(router.Short(), []string{"nas"}) {
		t.Errorf("offline: %v, short names %v", err, router.Short())
	}

	restarted := lanroute.NewRouter(nil)
	observeAgain, _ := feedLANRoutes(state, restarted)
	observeAgain([]api.UserMachine{lab}, nil, names, "example.test")
	if _, err := restarted.Resolve("nas.example.test", 22); !errors.Is(err, lanroute.ErrOffline) || restarted.Offline("wiki.example.test") == nil {
		t.Errorf("after a restart the offline machine's names are gone: %v", err)
	}

	lab.Online = true
	observe([]api.UserMachine{lab}, nil, names, "example.test")
	if _, err := router.Resolve("nas.example.test", 22); !errors.Is(err, lanroute.ErrNotRouted) || len(router.Short()) != 0 {
		t.Errorf("online without it: %v, short names %v", err, router.Short())
	}
}
