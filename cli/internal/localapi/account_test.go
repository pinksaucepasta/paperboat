package localapi

import (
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
			a.Workspaces[0].Machines = map[string]string{"machine_1": strings.Repeat("x", 600)}
		},
		"negative inbox": func(a *AccountStatus) { a.Workspaces[0].Inbox = -1 },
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
