package statedir

import (
	"os"
	"path/filepath"
)

// Ensure is P1's. Stub so P5 compiles and its tests run; removed at integration. P5 calls it as
// Ensure(record) right after WriteInstall: create root/ (0700, root) and user/{config,runtime,logs} (0700, owned by
// the login user), and RunDir() (0755) with RunDir()/user (0700, login user).
func Ensure(record Install) error {
	for _, dir := range []string{RootDir(), UpdateDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(RunDir(), 0o755); err != nil {
		return err
	}
	for _, dir := range []string{UserDir(), ConfigDir(), RuntimeDir(), LogDir(), filepath.Dir(WorkSocket())} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if os.Geteuid() == 0 && record.UID >= 0 {
			if err := os.Lchown(dir, record.UID, record.GID); err != nil {
				return err
			}
		}
	}
	return nil
}
