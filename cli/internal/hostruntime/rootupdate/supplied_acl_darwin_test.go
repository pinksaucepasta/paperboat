//go:build darwin

package rootupdate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A file whose mode looks closed but whose access list lets everyone write it is refused.
func TestOpenSuppliedRefusesAFileWithAnExtendedACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb-supplied")
	if err := os.WriteFile(path, []byte("supplied binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("chmod", "+a", "everyone allow write", path).CombinedOutput(); err != nil {
		t.Skipf("cannot add an access list entry here: %v: %s", err, out)
	}
	if _, err := unix.Getxattr(path, securityXattr, nil); errors.Is(err, unix.EPERM) {
		t.Skip("only root can read a file's access list here")
	}
	file, err := openSupplied(path)
	if err == nil {
		file.Close()
		t.Fatal("opened a file with an access list that lets everyone write it")
	}
}
