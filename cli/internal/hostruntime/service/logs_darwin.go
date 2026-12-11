//go:build darwin

package service

import (
	"cmp"
	"os"
	"os/user"
	"strconv"

	"howett.net/plist"
)

func prepareNativeServiceLogs(config Config, definition []byte) error {
	var paths struct {
		Out string `plist:"StandardOutPath"`
		Err string `plist:"StandardErrorPath"`
	}
	if _, err := plist.Unmarshal(definition, &paths); err != nil {
		return err
	}
	if paths.Out == "" && paths.Err == "" {
		return nil
	}
	if config.Kind == DaemonKind {
		// The daemon's log lives in the operator's own Library/Logs; launchd creates the file, not its folder.
		uid, gid := os.Geteuid(), os.Getegid()
		if uid == 0 {
			account, err := user.Lookup(config.User)
			if err != nil {
				return err
			}
			if uid, err = strconv.Atoi(account.Uid); err != nil {
				return err
			}
			if gid, err = strconv.Atoi(account.Gid); err != nil {
				return err
			}
		}
		return prepareOperatorLogDirectory(cmp.Or(config.Environment["HOME"], config.ConfigRoot), uid, gid)
	}
	return nil
}
