//go:build !windows

package main

import (
	"os"
	"strconv"
	"testing"
)

// asSudoCaller hands a file the test wrote to the account sudo runs it for, as that account would have written it:
// the root tests (tools/cli-root-tests.sh) run under sudo, where a token file must be the caller's own.
func asSudoCaller(t *testing.T, path string) {
	t.Helper()
	uid, err := strconv.Atoi(os.Getenv("SUDO_UID"))
	if os.Geteuid() != 0 || err != nil || uid == 0 {
		return
	}
	if err := os.Chown(path, uid, -1); err != nil {
		t.Fatal(err)
	}
}
