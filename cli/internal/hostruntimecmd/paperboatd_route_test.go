package hostruntimecmd

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// OpSetRoute stores the route in root/route for paperboatd's own requests (it never reads the login user's config),
// clearing it removes the file, and a paperboatd that is not root (user mode) leaves root/ alone.
func TestPaperboatdSetRoute(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	if got := statedir.RootRoute(); got != "" {
		t.Fatalf("no file: route %q", got)
	}
	if err := d.SetRoute(context.Background(), adminapi.SetRouteArgs{Route: "next"}); err != nil || statedir.RootRoute() != "next" {
		t.Fatalf("set: route %q, %v", statedir.RootRoute(), err)
	}
	for range 2 { // clearing twice: the second finds no file and still succeeds
		if err := d.SetRoute(context.Background(), adminapi.SetRouteArgs{}); err != nil || statedir.RootRoute() != "" {
			t.Fatalf("clear: route %q, %v", statedir.RootRoute(), err)
		}
	}
	if _, err := os.Stat(statedir.RouteFile()); !os.IsNotExist(err) {
		t.Fatalf("root/route stays after clearing: %v", err)
	}
	user := testPaperboatd(t, &fakePlatform{root: false})
	if err := user.SetRoute(context.Background(), adminapi.SetRouteArgs{Route: "next"}); err != nil || statedir.RootRoute() != "" {
		t.Fatalf("user mode: route %q, %v", statedir.RootRoute(), err)
	}
}
