//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"net"
	"strings"
	"testing"
)

type orderConn struct{ controlConn }

type orderListener struct {
	net.Listener
	name  string
	order *[]string
}

// L9 D1: where pf matches guard sockets by uid 0 (macOS), every path that ends leases withdraws their rules first
// and closes the sockets after; elsewhere the sockets still shut down first.
func TestRetireOrderFollowsThePlatform(t *testing.T) {
	for _, rulesFirst := range []bool{true, false} {
		var order []string
		restoreClose, restoreApply, restoreShutdown := closeAfterRules, applyPolicy, shutdownLease
		closeAfterRules = rulesFirst
		applyPolicy = func(_ context.Context, _ Config, leases []*guardedLease) error {
			order = append(order, "rules:"+strings.Repeat("L", len(leases)))
			return nil
		}
		shutdownLease = func(l net.Listener) error { order = append(order, "close:"+l.(*orderListener).name); return nil }
		conn := &orderConn{}
		g := &guardServer{cfg: Config{}, failures: make(chan error, 1), names: map[controlConn]map[string]string{},
			connections: map[controlConn]string{}, leases: map[string]*guardedLease{
				"a": {uid: "501", owner: conn, listener: &orderListener{name: "a", order: &order}},
			}}
		if err := g.releaseLeases(context.Background(), conn, map[string]*guardedLease{"a": g.leases["a"]}); err != nil {
			t.Fatal(err)
		}
		g.leases["b"] = &guardedLease{uid: "501", listener: &orderListener{name: "b", order: &order}}
		g.releaseUnclaimed()
		g.leases["c"] = &guardedLease{uid: "501", owner: conn, listener: &orderListener{name: "c", order: &order}}
		if err := g.closeOwned(); err != nil {
			t.Fatal(err)
		}
		closeAfterRules, applyPolicy, shutdownLease = restoreClose, restoreApply, restoreShutdown
		got := strings.Join(order, " ")
		want := "rules: close:a rules: close:b rules: close:c"
		if !rulesFirst {
			want = "close:a rules: close:b rules: close:c rules:"
			if releaseDefersPolicy {
				want = "close:a close:b rules: close:c rules:"
			}
		}
		if got != want {
			t.Fatalf("closeAfterRules=%v: order %q, want %q", rulesFirst, got, want)
		}
	}
}
