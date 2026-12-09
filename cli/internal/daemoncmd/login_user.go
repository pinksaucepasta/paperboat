package daemoncmd

import (
	"fmt"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// installRecord reads root/install.json and processEUID is this process's euid; tests replace both.
var (
	installRecord = statedir.ReadInstall
	processEUID   = os.Geteuid
)

// requireLoginUser refuses root for the commands paperboatd runs as the login user (__host, __sessions, __userdir):
// as root they would make root-owned state inside user/ (contract B8). Root passes only when the install record
// names root as the login user (a root-only computer or container). Windows has no euid; its pipes and the
// installer's ACLs bound who runs them.
func requireLoginUser(name string) error {
	if processEUID() != 0 {
		return nil
	}
	if record, err := installRecord(); err == nil && record.UID == 0 {
		return nil
	}
	return fmt.Errorf("pb daemon %s runs as this computer's login user, not root; Paperboat starts it itself (pb service start)", name)
}
