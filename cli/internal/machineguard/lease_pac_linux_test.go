package machineguard

import (
	"errors"
	"net/http"
	"os/user"
	"slices"
	"testing"
)

func TestBrowsersAreNeverPointedAtAnEndpointNobodyServes(t *testing.T) {
	var steps []string
	busy := errors.New("the port is taken")
	pac := browserPAC{
		serve:  func() (*http.Server, error) { steps = append(steps, "serve"); return nil, busy },
		point:  func(string) error { steps = append(steps, "point"); return nil },
		remove: func() error { steps = append(steps, "remove"); return nil },
	}
	if err := pac.set(true); !errors.Is(err, busy) || !slices.Equal(steps, []string{"serve", "remove"}) {
		t.Fatalf("%v %v", steps, err)
	}
	steps = nil
	pac.serve = func() (*http.Server, error) { steps = append(steps, "serve"); return &http.Server{}, nil }
	for _, needed := range []bool{true, true, false, false} {
		if err := pac.set(needed); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(steps, []string{"serve", "point", "point", "remove", "remove"}) || pac.server != nil {
		t.Fatalf("%v %v", steps, pac.server)
	}
}

// The policy is for every user of the computer: only the one Paperboat is installed for brings it about.
func TestOnlyTheLoginUserSetsTheBrowsersExitNode(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	conn := &pacConn{}
	g := &guardServer{cfg: Config{LoginUser: func() string { return me.Username }}, connections: map[controlConn]string{conn: me.Uid}}
	if _, err := g.handle(t.Context(), conn, "54321", request{Operation: "tunnel_pac", PAC: userPAC}); err == nil || len(g.leasePAC) != 0 {
		t.Fatalf("another user's was taken: %v", err)
	}
	if _, err := g.handle(t.Context(), conn, me.Uid, request{Operation: "tunnel_pac", PAC: userPAC}); err != nil || len(g.leasePAC) != 1 {
		t.Fatal(err)
	}
}
