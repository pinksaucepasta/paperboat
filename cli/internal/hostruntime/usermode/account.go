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
