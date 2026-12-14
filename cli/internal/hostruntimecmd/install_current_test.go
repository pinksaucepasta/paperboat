package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// serviceAnswers makes paperboatd's status report server as the installation's (an error: the service is down).
func serviceAnswers(t *testing.T, server string, err error) {
	t.Helper()
	old := adminCall
	t.Cleanup(func() { adminCall = old })
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		result, _ := json.Marshal(adminapi.Status{Version: "1", ControlURL: server})
		return adminapi.Response{OK: true, Result: result}, err
	}
}

// Another server always installs; otherwise the caller's check decides. The installed server is paperboatd's.
func TestAlreadyCurrent(t *testing.T) {
	asked := 0
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { asked++; return true })
	const server = "https://api.example.test"
	serviceAnswers(t, server+"/", nil)
	if !alreadyCurrent(ctx, installsource.Source{}, "") || !alreadyCurrent(ctx, installsource.Source{}, server) {
		t.Fatal("the active build with no or the same server is not current")
	}
	for name, current := range map[string]bool{
		"another server": alreadyCurrent(ctx, installsource.Source{}, "https://other.example.test"),
		"no check":       alreadyCurrent(context.Background(), installsource.Source{}, ""),
	} {
		if current {
			t.Errorf("%s: counted as current", name)
		}
	}
	serviceAnswers(t, "", errors.New("no socket"))
	if alreadyCurrent(ctx, installsource.Source{}, server) {
		t.Error("a selected server counted as the installation's while paperboatd does not answer")
	}
	if asked != 2 {
		t.Fatalf("check asked %d times, want 2", asked)
	}
}
