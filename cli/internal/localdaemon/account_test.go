package localdaemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

type accountMachineSource struct {
	*scriptedMachineSource
	mu      sync.Mutex
	account *localapi.AccountStatus
	err     error
}

func (s *accountMachineSource) ReadAccount(context.Context, bool) (*localapi.AccountStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.account, s.err
}

func (s *accountMachineSource) set(account *localapi.AccountStatus, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.account, s.err = account, err
}

// The snapshot carries the account the menu bar app shows: published with the machine list, kept through a failed
// read (the menu keeps what it showed), dropped when no client wants it and when the computer is signed out.
func TestInventoryPublishesTheAccountForTheMenuBarApp(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	machines := []api.UserMachine{{ID: "machine_1", Alias: "studio"}}
	ok := machineResult{machines: machines}
	source := &accountMachineSource{scriptedMachineSource: &scriptedMachineSource{results: []machineResult{ok, ok, ok, ok, {err: api.ErrUnauthenticated}}}}
	account := &localapi.AccountStatus{Email: "dev@example.test", ConsoleURL: "https://console.example.test", Workspaces: []localapi.WorkspaceStatus{
		{ID: "personal", Name: "Personal", Kind: "personal", Machines: map[string]string{"machine_1": "studio"}, Inbox: 2},
	}}
	source.set(account, nil)
	inventory, store := newTestInventory(t, source, func() time.Time { return now })
	published := func() *localapi.AccountStatus {
		t.Helper()
		snapshot, err := store.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := snapshot.Validate(); err != nil {
			t.Fatalf("snapshot does not validate: %v", err)
		}
		return snapshot.Account
	}

	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := published(); got == nil || got.Email != "dev@example.test" || got.Workspaces[0].Inbox != 2 {
		t.Fatalf("account %+v", got)
	}
	source.set(nil, errors.New("team inbox unavailable"))
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatalf("a failed account read failed the refresh: %v", err)
	}
	if got := published(); got == nil || got.Email != "dev@example.test" {
		t.Fatalf("a failed read dropped the account: %+v", got)
	}
	source.set(nil, nil) // the menu bar app was removed
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := published(); got != nil {
		t.Fatalf("account %+v with no client wanting it", got)
	}
	source.set(account, nil)
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = inventory.Refresh(context.Background()) // signed out
	if got := published(); got != nil {
		t.Fatalf("a signed-out snapshot kept the account %+v", got)
	}
}
