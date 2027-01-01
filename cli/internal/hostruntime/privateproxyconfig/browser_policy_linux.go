package privateproxyconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// browserPolicyRoots is where the Chrome-family browsers on Linux read settings for every user of the computer. They take a
// change while they run.
var browserPolicyRoots = []string{"/etc/opt/chrome", "/etc/chromium", "/etc/opt/edge", "/etc/brave", "/etc/opt/vivaldi"}

// browserPolicyFile sorts before a company's own file, which then wins.
const browserPolicyFile = "policies/managed/00-paperboat-exit-node.json"

type browserPolicy struct {
	ProxySettings struct {
		ProxyMode   string
		ProxyPacURL string `json:"ProxyPacUrl"`
	}
}

// SetBrowserPolicy points the browsers at pacURL, the machine guard's, which answers each user of the computer for
// themselves. Only root can.
func SetBrowserPolicy(pacURL string) error { return setBrowserPolicy(browserPolicyRoots, pacURL) }

func setBrowserPolicy(roots []string, pacURL string) error {
	if !httptransport.IsOwnPAC(pacURL) {
		return ErrUntrustedPAC
	}
	var policy browserPolicy
	policy.ProxySettings.ProxyMode, policy.ProxySettings.ProxyPacURL = "pac_script", pacURL
	body, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	var failed error
	for _, root := range roots {
		path := filepath.Join(root, browserPolicyFile)
		if companyProxy(filepath.Dir(path)) {
			continue
		}
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err == nil {
			err = atomicfile.Write(path, body, atomicfile.Options{Mode: 0o644, OwnerUID: -1, OwnerGID: -1})
		}
		failed = errors.Join(failed, err)
	}
	return failed
}

// companyProxy reports that another file in folder sets a proxy.
func companyProxy(folder string) bool {
	files, _ := filepath.Glob(filepath.Join(folder, "*.json")) // the pattern is well-formed
	return slices.ContainsFunc(files, func(path string) bool {
		body, err := os.ReadFile(path)
		return filepath.Base(path) != filepath.Base(browserPolicyFile) && err == nil && bytes.Contains(body, []byte(`"Proxy`))
	})
}

// RemoveBrowserPolicy removes the files and the folders that are empty then.
func RemoveBrowserPolicy() error { return removeBrowserPolicy(browserPolicyRoots) }

func removeBrowserPolicy(roots []string) error {
	var failed error
	for _, root := range roots {
		path := filepath.Join(root, browserPolicyFile)
		if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		for folder := filepath.Dir(path); folder != filepath.Dir(root) && os.Remove(folder) == nil; folder = filepath.Dir(folder) {
		}
	}
	return failed
}

// browserPolicySet reports that the browsers are pointed at Paperboat's PAC.
func browserPolicySet() bool {
	for _, root := range browserPolicyRoots {
		var policy browserPolicy
		body, err := os.ReadFile(filepath.Join(root, browserPolicyFile))
		if err == nil && json.Unmarshal(body, &policy) == nil && httptransport.IsOwnPAC(policy.ProxySettings.ProxyPacURL) {
			return true
		}
	}
	return false
}
