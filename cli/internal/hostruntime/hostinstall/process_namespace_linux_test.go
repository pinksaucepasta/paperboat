package hostinstall

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// A container's pb shows in the host's /proc with the same uid and path; only this pid and mount namespace is ours.
func TestProcessScansLeaveOtherNamespacesAlone(t *testing.T) {
	root := t.TempDir()
	binary := "/usr/local/bin/pb"
	add := func(name, pidNamespace, mountNamespace string) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(dir, "ns"), 0o700); err != nil {
			t.Fatal(err)
		}
		for link, target := range map[string]string{"exe": binary, "ns/pid": pidNamespace, "ns/mnt": mountNamespace} {
			if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte("pb\x00daemon\x00__sessions\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const ours, container, mounted = 2000000001, 2000000002, 2000000003
	add("self", "pid:[1]", "mnt:[1]")
	add(strconv.Itoa(ours), "pid:[1]", "mnt:[1]")
	add(strconv.Itoa(container), "pid:[2]", "mnt:[1]")
	add(strconv.Itoa(mounted), "pid:[1]", "mnt:[2]")
	replaced := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = replaced })
	check := func(how string) {
		t.Helper()
		for what, list := range map[string]func() ([]int, error){
			"sessions":  func() ([]int, error) { return SessionsProcesses(t.Context(), binary, os.Getuid()) },
			"uninstall": func() ([]int, error) { return installedProcesses(t.Context(), binary, os.Getuid()) },
		} {
			pids, err := list()
			if err != nil || !slices.Equal(pids, []int{ours}) {
				t.Errorf("%s: %s scan = %v, %v; want only %d", how, what, pids, err, ours)
			}
		}
	}
	check("namespace links")

	// Without readable links of its own, the scan still works and still leaves the other namespaces alone.
	for name, seen := range map[string][2]string{
		"self": {"1", "host"}, strconv.Itoa(ours): {"1", "host"},
		strconv.Itoa(container): {"1\t7", "host"}, strconv.Itoa(mounted): {"1", "container"},
	} {
		dir := filepath.Join(root, name)
		for file, content := range map[string]string{"status": "Name:\tpb\nNSpid:\t" + seen[0] + "\n", "mountinfo": seen[1] + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.RemoveAll(filepath.Join(root, "self", "ns")); err != nil {
		t.Fatal(err)
	}
	check("no namespace links")
}
