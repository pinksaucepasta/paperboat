//go:build !windows

package usermode

import (
	"os"
	"testing"
)

// `docker run --user 4711`: no account database entry, so the uid itself is the account.
func TestCurrentAccountWithoutADatabaseEntry(t *testing.T) {
	old := euid
	t.Cleanup(func() { euid = old })
	euid = func() int { return 1987654321 }
	t.Setenv("USER", "")
	t.Setenv("HOME", "/state/")
	account, err := CurrentAccount()
	if err != nil || account.Uid != "1987654321" || account.Username != "1987654321" || account.HomeDir != "/state" {
		t.Fatalf("%+v %v", account, err)
	}
	t.Setenv("HOME", "")
	if _, err := CurrentAccount(); err == nil {
		t.Fatal("an account without a home was accepted")
	}
	euid = os.Geteuid
	t.Setenv("HOME", "/state")
	t.Setenv("USER", "mallory")
	if account, err := CurrentAccount(); err != nil || account.HomeDir == "/state" || account.Username == "mallory" {
		t.Fatalf("a listed account came from the environment: %+v %v", account, err)
	}
}
