package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

func TestWorkSocketRefusalNamesTheLoginUserOrOffline(t *testing.T) {
	originalStatus, originalName, originalAdmin := adminStatusForRefusal, currentAccountName, processIsAdmin
	t.Cleanup(func() {
		adminStatusForRefusal, currentAccountName, processIsAdmin = originalStatus, originalName, originalAdmin
	})
	processIsAdmin = func() bool { return false }
	status := adminapi.Status{LoginUser: "alice", Online: true}
	adminStatusForRefusal = func(context.Context) (adminapi.Status, error) { return status, nil }

	currentAccountName = func() string { return "mallory" }
	if err := workSocketRefusal(); err == nil || err.Error() != adminclient.OtherAccountMessage("alice") {
		t.Fatalf("other account: %v", err)
	}
	currentAccountName = func() string { return `HOST\Alice` }
	if err := workSocketRefusal(); err != nil {
		t.Fatalf("login user online: %v", err)
	}
	status.Online = false
	if err := workSocketRefusal(); err == nil || err.Error() != "Paperboat is offline: pb service start" {
		t.Fatalf("offline: %v", err)
	}
	adminStatusForRefusal = func(context.Context) (adminapi.Status, error) { return adminapi.Status{}, errors.New("down") }
	if err := workSocketRefusal(); err != nil {
		t.Fatalf("service down keeps the caller's message: %v", err)
	}
}
