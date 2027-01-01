package localapi

import (
	"reflect"
	"strings"
	"testing"
)

// A client checks the account the daemon sent before showing it: names without control characters, ids the daemon
// could have made, a console address the menu may open, bounded sizes.
func TestAccountStatusValidation(t *testing.T) {
	good := AccountStatus{Email: "dev@example.test", ConsoleURL: "https://console.example.test", Workspaces: []WorkspaceStatus{
		{ID: "personal", Name: "Personal", Kind: "personal", Machines: map[string]string{"machine_1": "studio"}, Inbox: 1},
		{ID: "team-a", Name: "Team A", Kind: "team", Machines: map[string]string{}},
	}}
	if !good.validate() {
		t.Fatal("a good account was refused")
	}
	for name, change := range map[string]func(*AccountStatus){
		"console script":   func(a *AccountStatus) { a.ConsoleURL = "javascript:alert(1)" },
		"console relative": func(a *AccountStatus) { a.ConsoleURL = "/console" },
		"email newline":    func(a *AccountStatus) { a.Email = "dev@example.test\nx" },
		"workspace id":     func(a *AccountStatus) { a.Workspaces[0].ID = "a b" },
		"workspace name":   func(a *AccountStatus) { a.Workspaces[0].Name = "" },
		"machine id":       func(a *AccountStatus) { a.Workspaces[0].Machines = map[string]string{"../x": "studio"} },
		"machine name": func(a *AccountStatus) {
			a.Workspaces[0].Machines = map[string]string{"machine_1": strings.Repeat("x", maximumText+1)}
		},
		"negative inbox": func(a *AccountStatus) { a.Workspaces[0].Inbox = -1 },
		"exit node id":   func(a *AccountStatus) { a.ExitNodes = []ExitNode{{ID: "../x", Name: "nas"}} },
		"exit node name": func(a *AccountStatus) { a.ExitNodes = []ExitNode{{ID: "machine_1"}} },
		"too many":       func(a *AccountStatus) { a.Workspaces = make([]WorkspaceStatus, maxWorkspaces+1) },
	} {
		account := good
		account.Workspaces = append([]WorkspaceStatus(nil), good.Workspaces...)
		change(&account)
		if account.validate() {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The daemon publishes the account cleaned: what validate refuses is left out, never the whole snapshot.
func TestAccountStatusSanitizedAlwaysValidates(t *testing.T) {
	dirty := AccountStatus{Email: "dev\n", ConsoleURL: "javascript:x", Workspaces: make([]WorkspaceStatus, 0, maxWorkspaces+2)}
	dirty.Workspaces = append(dirty.Workspaces,
		WorkspaceStatus{ID: "personal", Name: "Personal", Kind: "personal", Machines: map[string]string{"machine_1": "studio", "bad id": "x", "machine_2": ""}, Inbox: 1},
		WorkspaceStatus{ID: "team-x", Name: "", Kind: "team"})
	for i := range maxWorkspaces + 2 {
		dirty.Workspaces = append(dirty.Workspaces, WorkspaceStatus{ID: "team-" + strings.Repeat("a", i%5+1), Name: "Team", Kind: "team"})
	}
	dirty.ExitNodes = []ExitNode{{ID: "bad id", Name: "x"}, {ID: "machine_2", Name: "nas", Online: true, Workspaces: []string{"personal"}}, {ID: "machine_3"}}
	clean := dirty.Sanitized()
	if !clean.validate() {
		t.Fatalf("the sanitized account does not validate: %+v", clean)
	}
	if clean.Email != "" || clean.ConsoleURL != "" || len(clean.Workspaces) != maxWorkspaces {
		t.Fatalf("email %q console %q workspaces %d", clean.Email, clean.ConsoleURL, len(clean.Workspaces))
	}
	if personal := clean.Workspaces[0]; personal.ID != "personal" || len(personal.Machines) != 1 || personal.Machines["machine_1"] != "studio" || personal.Inbox != 1 {
		t.Fatalf("personal %+v", personal)
	}
	if len(clean.ExitNodes) != 1 || !reflect.DeepEqual(clean.ExitNodes[0], dirty.ExitNodes[1]) {
		t.Fatalf("exit nodes %+v", clean.ExitNodes)
	}
	if clean.Workspaces[1].ID == "team-x" {
		t.Fatal("a workspace without a name was kept")
	}
	if good := (AccountStatus{Email: "dev@example.test", Workspaces: []WorkspaceStatus{}}); !reflect.DeepEqual(good.Sanitized(), good) {
		t.Fatal("a valid account changed")
	}
}
