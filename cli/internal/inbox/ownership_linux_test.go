//go:build linux

package inbox

import (
	"os"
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

// Only the caller's own Inbox is accepted, root included: no other account's (the container service account is gone).
func TestOwnershipOnlyTheCallersOwn(t *testing.T) {
	old := currentEUID
	t.Cleanup(func() { currentEUID = old })
	for _, tc := range []struct {
		name      string
		euid      int
		owner     uint32
		mode      os.FileMode
		wantError bool
	}{
		{"root, own inbox", 0, 0, 0o700, false},
		{"root, uid-10001 inbox", 0, 10001, 0o700, true},
		{"non-root, own inbox", 1000, 1000, 0o700, false},
		{"non-root, other user's inbox", 1000, 1001, 0o700, true},
		{"non-root, own inbox group-writable", 1000, 1000, 0o770, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currentEUID = func() int { return tc.euid }
			info := modeInfo{statInfo{stat: syscall.Stat_t{Uid: tc.owner}}, tc.mode}
			if err := validateInboxPath("/workspace/Paperboat/Inbox", info); (err != nil) != tc.wantError {
				t.Fatalf("validateInboxPath error = %v, want error %v", err, tc.wantError)
			}
		})
	}
}

type modeInfo struct {
	statInfo
	mode os.FileMode
}

func (m modeInfo) Mode() os.FileMode { return os.ModeDir | m.mode }
