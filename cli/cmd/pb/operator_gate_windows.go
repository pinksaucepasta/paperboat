package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Seams for tests: reading user\ and asking paperboatd who its login user is.
var (
	operatorUserDirStat = os.Lstat
	operatorLoginUser   = serviceLoginUser
)

// installedOperator reports whether this account is the install's login user. user\ is open only to SYSTEM,
// elevated Administrators and the login user (statedir.Ensure's protected DACL; a filtered token's Administrators
// membership is deny-only), so a non-elevated account that can read it is the login user and one refused access is
// another account, named by paperboatd's status (any local account may ask; "" when the service does not answer).
// ErrNotInstalled when Base() is absent.
func installedOperator() (self bool, name string, err error) {
	if _, err := os.Lstat(statedir.Base()); errors.Is(err, fs.ErrNotExist) {
		return false, "", statedir.ErrNotInstalled
	}
	info, err := operatorUserDirStat(statedir.UserDir())
	switch {
	case errors.Is(err, fs.ErrPermission):
		return false, operatorLoginUser(), nil
	case err != nil:
		return false, "", err
	case !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0:
		return false, "", fmt.Errorf("%s is not a directory (a link or a file is in its place)", statedir.UserDir())
	}
	return true, "", nil
}

func serviceLoginUser() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
	var status adminapi.Status
	if err != nil || json.Unmarshal(response.Result, &status) != nil {
		return ""
	}
	return status.LoginUser
}
