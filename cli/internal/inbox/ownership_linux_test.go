//go:build linux

package inbox

import (
	"errors"
	"os"
	"os/user"
	"syscall"
	"testing"
	"time"
)

type statInfo struct{ stat syscall.Stat_t }

func (s statInfo) Name() string       { return "Inbox" }
func (s statInfo) Size() int64        { return 0 }
func (s statInfo) Mode() os.FileMode  { return os.ModeDir | 0o700 }
func (s statInfo) ModTime() time.Time { return time.Time{} }
func (s statInfo) IsDir() bool        { return true }
func (s statInfo) Sys() any           { return &s.stat }

func TestOwnershipServiceAccountOnlyForRoot(t *testing.T) {
	oldEUID, oldLookup := currentEUID, lookupServiceAccount
	t.Cleanup(func() { currentEUID, lookupServiceAccount = oldEUID, oldLookup })
	lookupServiceAccount = func() (*user.User, error) { return &user.User{Uid: "10001", Username: "paperboat"}, nil }
	owned := func(uid uint32) os.FileInfo { return statInfo{stat: syscall.Stat_t{Uid: uid}} }
	for _, tc := range []struct {
		name      string
		euid      int
		owner     uint32
		mode      os.FileMode
		wantError bool
	}{
		{"root CLI, service-account inbox", 0, 10001, 0o700, false},
		{"root CLI, other user's inbox", 0, 1000, 0o700, true},
		{"root CLI, service-account inbox group-writable", 0, 10001, 0o770, true},
		{"non-root CLI, service-account inbox", 1000, 10001, 0o700, true},
		{"non-root CLI, other user's inbox", 1000, 1001, 0o700, true},
		{"non-root CLI, own inbox", 1000, 1000, 0o700, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currentEUID = func() int { return tc.euid }
			info := modeInfo{statInfo{stat: syscall.Stat_t{Uid: tc.owner}}, tc.mode}
			if err := validateInboxPath("/workspace/Paperboat/Inbox", info); (err != nil) != tc.wantError {
				t.Fatalf("validateInboxPath error = %v, want error %v", err, tc.wantError)
			}
		})
	}
	currentEUID = func() int { return 0 }
	lookupServiceAccount = func() (*user.User, error) { return nil, errors.New("no such user") }
	if ownedByCurrentUser(owned(10001)) {
		t.Fatal("root accepted a non-root owner with no service account on this machine")
	}
	lookupServiceAccount = func() (*user.User, error) { return &user.User{Uid: "0"}, nil }
	if ownedByCurrentUser(owned(10001)) {
		t.Fatal("a uid-0 service account widened ownership")
	}
}

type modeInfo struct {
	statInfo
	mode os.FileMode
}

func (m modeInfo) Mode() os.FileMode { return os.ModeDir | m.mode }
