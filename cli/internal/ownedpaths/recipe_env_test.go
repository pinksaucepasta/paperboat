package ownedpaths

import "testing"

// The recipe ENV's records in a user's Paperboat directory (cli/internal/systemenv RecordPath and its lock) are owned,
// so pb uninstall and pb reset remove them.
func TestRecipeEnvRecordsAreOwned(t *testing.T) {
	for _, root := range []string{"/home/u/.config/paperboat", "C:/Users/u/AppData/Local/Paperboat"} {
		for _, name := range []string{"env-hook.json", "env-hook.json.lock", "recipe-env.json", "recipe-env.json.lock"} {
			if _, ok := ForRoot(root).Child(name); !ok {
				t.Errorf("%s/%s is not owned; pb uninstall would leave it", root, name)
			}
		}
	}
}
