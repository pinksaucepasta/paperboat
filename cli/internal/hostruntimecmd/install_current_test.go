package hostruntimecmd

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// Another server always installs; otherwise the caller's check decides.
func TestAlreadyCurrent(t *testing.T) {
	asked := 0
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { asked++; return true })
	const server = "https://api.example.test"
	if !alreadyCurrent(ctx, installsource.Source{}, "", server) || !alreadyCurrent(ctx, installsource.Source{}, server, server+"/") {
		t.Fatal("the active build with no or the same server is not current")
	}
	for name, current := range map[string]bool{
		"another server": alreadyCurrent(ctx, installsource.Source{}, "https://other.example.test", server),
		"no check":       alreadyCurrent(context.Background(), installsource.Source{}, "", server),
	} {
		if current {
			t.Errorf("%s: counted as current", name)
		}
	}
	if asked != 2 {
		t.Fatalf("check asked %d times, want 2", asked)
	}
}
