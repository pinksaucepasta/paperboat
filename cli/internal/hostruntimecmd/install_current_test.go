package hostruntimecmd

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// --force, an offline bundle and another server always install; otherwise the caller's check decides.
func TestAlreadyCurrent(t *testing.T) {
	asked := 0
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { asked++; return true })
	const server = "https://api.example.test"
	if !alreadyCurrent(ctx, installsource.Source{}, false, "", "", server) || !alreadyCurrent(ctx, installsource.Source{}, false, "", server, server+"/") {
		t.Fatal("the active build with no or the same server is not current")
	}
	for name, current := range map[string]bool{
		"force":          alreadyCurrent(ctx, installsource.Source{}, true, "", "", server),
		"bundle":         alreadyCurrent(ctx, installsource.Source{}, false, "/x.pb-update", "", server),
		"another server": alreadyCurrent(ctx, installsource.Source{}, false, "", "https://other.example.test", server),
		"no check":       alreadyCurrent(context.Background(), installsource.Source{}, false, "", "", server),
	} {
		if current {
			t.Errorf("%s: counted as current", name)
		}
	}
	if asked != 2 {
		t.Fatalf("check asked %d times, want 2", asked)
	}
}
