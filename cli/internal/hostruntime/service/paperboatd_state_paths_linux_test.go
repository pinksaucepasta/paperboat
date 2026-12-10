//go:build linux

package service

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The installer's state (root/: install record, update state, recipe binding, applied ENV) is root's alone and
// apart from the login user's runtime state (user/), and the paperboatd unit asks systemd for no state, runtime,
// cache, logs or configuration directory: systemd would then chown or chmod a directory Paperboat owns.
func TestPlatformPathsKeepLinuxInstallerStateOutsideSystemdStateDirectory(t *testing.T) {
	root, user := statedir.RootDir(), statedir.UserDir()
	below := func(path, dir string) bool { return strings.HasPrefix(path, dir+string(filepath.Separator)) }
	if root == user || below(root, user) || below(user, root) || below(statedir.RuntimeDir(), root) || below(statedir.ConfigDir(), root) {
		t.Fatalf("installer state overlaps the login user's state: root=%s user=%s", root, user)
	}
	for _, path := range []string{statedir.InstallFile(), statedir.UpdateDir(), statedir.RecipeBindingFile(), statedir.SystemEnvAppliedFile(), statedir.OfflineFile()} {
		if filepath.Dir(path) != root {
			t.Errorf("%s is not in root/ (%s)", path, root)
		}
	}
	unit := string(PaperboatdSystemdUnitText())
	for _, option := range []string{"StateDirectory", "RuntimeDirectory", "CacheDirectory", "LogsDirectory", "ConfigurationDirectory"} {
		if strings.Contains(unit, option) {
			t.Errorf("the paperboatd unit sets %s", option)
		}
	}
}
