package usermode

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
)

// CurrentAccount is the account of this process's effective uid. `docker run --user 4711` and Kubernetes' runAsUser
// give a uid no account database entry: then it is that uid by number (USER when set) with HOME as its home, so such a
// container pairs and serves like any other. Root always has an entry, and a uid with one never uses the environment.
func CurrentAccount() (*user.User, error) {
	if runtime.GOOS == "windows" {
		return user.Current()
	}
	uid := strconv.Itoa(euid())
	account, err := user.LookupId(uid)
	if err == nil {
		return account, nil
	}
	home := os.Getenv("HOME")
	if euid() <= 0 || !filepath.IsAbs(home) {
		return nil, err
	}
	name := os.Getenv("USER")
	if name == "" {
		name = uid
	}
	return &user.User{Uid: uid, Gid: strconv.Itoa(os.Getegid()), Username: name, Name: name, HomeDir: filepath.Clean(home)}, nil
}

// CABundleVariables name a list of certificate authorities to OpenSSL and Go, curl and Python requests, git, and Node.
// A user-mode paperboatd sets them for its children (machineguard.CABundleEnvironment), and those for every terminal and
// command (process.BaseEnvironment).
var CABundleVariables = []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS"}
