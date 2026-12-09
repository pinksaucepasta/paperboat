package daemoncmd

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Root may run the login user's commands only on a computer whose install record names root as the login user.
func TestRequireLoginUserRefusesRootUnlessTheInstallNamesRoot(t *testing.T) {
	previousRecord, previousEUID := installRecord, processEUID
	t.Cleanup(func() { installRecord, processEUID = previousRecord, previousEUID })
	installRecord = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	processEUID = func() int { return 1000 }
	if err := requireLoginUser("__host"); err != nil {
		t.Fatalf("login user refused: %v", err)
	}
	processEUID = func() int { return 0 }
	for _, c := range []struct {
		record statedir.Install
		err    error
		ok     bool
	}{
		{statedir.Install{LoginUser: "root", UID: 0}, nil, true},
		{statedir.Install{LoginUser: "ana", UID: 1000}, nil, false},
		{statedir.Install{}, statedir.ErrNotInstalled, false},
		{statedir.Install{}, errors.New("unreadable"), false},
	} {
		installRecord = func() (statedir.Install, error) { return c.record, c.err }
		if err := requireLoginUser("__host"); (err == nil) != c.ok {
			t.Fatalf("record %+v %v: err %v", c.record, c.err, err)
		}
	}
}
