package main

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// currentAccountSID is this process's account; a seam for tests.
var currentAccountSID = func() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

// refuseOtherElevatedAccount refuses an elevated account other than the install's login user for a command that uses
// the login user's state. Windows cannot continue as the login user the way root does on Unix (that needs its
// credentials), and what this account wrote under user\ (config, credentials) would carry its own SID in an
// owner-only ACL, which the login user's pb then cannot read. Exempt commands (install, doctor, ...) stay open.
func refuseOtherElevatedAccount(args []string) error {
	root := newRootCommand()
	root.InitDefaultHelpCmd()
	command, rest, err := root.Find(args)
	if err != nil {
		return nil // cobra reports the unknown command; nothing runs
	}
	_ = command.ParseFlags(rest)
	if !operatorGateApplies(command) {
		return nil
	}
	record, err := readInstall()
	if errors.Is(err, statedir.ErrNotInstalled) {
		return nil
	}
	if err != nil {
		return err
	}
	sid, err := currentAccountSID()
	if err != nil {
		return err
	}
	if strings.EqualFold(sid, record.SID) {
		return nil
	}
	return localArgumentError(adminclient.OtherAccountMessage(record.LoginUser) + " Run this command as " + record.LoginUser + ".")
}
