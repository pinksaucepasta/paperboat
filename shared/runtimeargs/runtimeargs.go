// Package runtimeargs reads the startup arguments pbh's installation supervisor wrote for a node's edge or relay.
package runtimeargs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Expand turns "run --state-dir DIR" into the arguments in DIR/runtime.args; any other args are returned as they are.
// It reports whether args asked for that.
func Expand(args []string) ([]string, bool, error) {
	if len(args) != 3 || args[0] != "run" || args[1] != "--state-dir" {
		return args, false, nil
	}
	if !filepath.IsAbs(args[2]) {
		return nil, true, errors.New("runtime state directory must be absolute")
	}
	var out []string
	b, e := os.ReadFile(filepath.Join(args[2], "runtime.args"))
	if e == nil {
		e = json.Unmarshal(b, &out)
	}
	if e != nil {
		return nil, true, fmt.Errorf("cannot read the node's startup settings; finish adding this node in the console or the admin panel: %w", e)
	}
	if len(out) == 0 {
		return nil, true, errors.New("cannot read the node's startup settings; finish adding this node in the console or the admin panel")
	}
	return out, true, nil
}
