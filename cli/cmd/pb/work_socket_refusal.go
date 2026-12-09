package main

import (
	"context"
	"os/user"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
)

// adminStatusForRefusal and currentAccountName are seams for tests.
var (
	adminStatusForRefusal = daemoncmd.AdminStatus
	currentAccountName    = func() string {
		account, err := user.Current()
		if err != nil {
			return ""
		}
		return account.Username
	}
)

// workSocketRefusal explains a work socket this account cannot reach (Fable A6): another local account cannot even
// connect to it (RunDir/user is the login user's, 0700), so the CLI asks paperboatd's status, which anyone may, and
// says who uses Paperboat here, or that the machine is offline. nil when paperboatd does not answer or neither
// applies; the caller keeps its own message then.
func workSocketRefusal() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := adminStatusForRefusal(ctx)
	if err != nil {
		return nil
	}
	if status.LoginUser != "" && !sameAccount(currentAccountName(), status.LoginUser) && !processIsAdmin() {
		return &adminclient.Refusal{Message: adminclient.OtherAccountMessage(status.LoginUser)}
	}
	if !status.Online {
		return &adminclient.Refusal{Message: "Paperboat is offline: pb service start"}
	}
	return nil
}

// sameAccount compares account names; on Windows user.Current gives DOMAIN\name and the record may name either.
func sameAccount(current, recorded string) bool {
	if current == "" {
		return true // unknown: never accuse the caller of being someone else
	}
	trim := func(name string) string {
		if i := strings.LastIndexByte(name, '\\'); i >= 0 {
			name = name[i+1:]
		}
		return strings.ToLower(name)
	}
	return strings.EqualFold(current, recorded) || trim(current) == trim(recorded)
}
