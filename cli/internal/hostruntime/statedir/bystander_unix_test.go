//go:build linux || darwin

package statedir

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The helper process: leave root for the bystander account, then try each path in PB_STATEDIR_BYSTANDER_PATHS.
func TestAnotherAccountHelper(t *testing.T) {
	ids := strings.Split(os.Getenv("PB_STATEDIR_BYSTANDER"), ":")
	if len(ids) != 2 {
		t.Skip("helper process")
	}
	uid, gid := accountID(ids[0]), accountID(ids[1])
	if err := syscall.Setgroups([]int{gid}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setgid(gid); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setuid(uid); err != nil {
		t.Fatal(err)
	}
	for _, path := range strings.Fields(os.Getenv("PB_STATEDIR_BYSTANDER_PATHS")) {
		var err error
		if strings.HasSuffix(path, ".sock") {
			var connection net.Conn
			if connection, err = net.Dial("unix", path); err == nil {
				connection.Close()
			}
		} else {
			_, err = os.ReadFile(path)
		}
		fmt.Printf("%s=%v\n", filepath.Base(path), err == nil)
	}
}

// Another OS account on the machine gets nothing from the installation: not root/ (install record, update state),
// not the login user's user/ (machine identity, credentials), not the work socket. Only the 0700 directories Ensure
// makes stand in its way: every file here is readable and the socket open to all, and Base() itself is reachable.
func TestAnotherAccountGetsNothingFromTheInstallation(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to make the layout and to become another account")
	}
	bystander, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account:", err)
	}
	dir, err := os.MkdirTemp("/tmp", "pb-other-") // short: the socket path must fit macOS's 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetBaseForTest(filepath.Join(dir, "state"), filepath.Join(dir, "run")))
	record := Install{LoginUser: "someone", UID: 4242, GID: 4243}
	if err := Ensure(record); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(Base(), "public")
	rootFile := filepath.Join(RootDir(), "install-record")
	identity := filepath.Join(UserDir(), "machine-identity")
	for _, path := range []string{public, rootFile, identity} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(identity, record.UID, record.GID); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", WorkSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(WorkSocket(), 0o666); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestAnotherAccountHelper$", "-test.v")
	command.Env = append(os.Environ(), "PB_STATEDIR_BYSTANDER="+bystander.Uid+":"+bystander.Gid,
		"PB_STATEDIR_BYSTANDER_PATHS="+strings.Join([]string{public, rootFile, identity, WorkSocket()}, " "))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	for _, want := range []string{"public=true\n", "install-record=false\n", "machine-identity=false\n", "pb.sock=false\n"} {
		if !strings.Contains(string(output), want) {
			t.Fatalf("bystander said %s, want %q", output, want)
		}
	}
}

// accountID reads a uid or gid as the account database spells it: macOS's nobody is -2, the 32-bit 4294967294.
func accountID(value string) int {
	id, _ := strconv.ParseInt(value, 10, 64)
	return int(uint32(int32(id)))
}
