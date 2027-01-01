//go:build linux || darwin

// Package ospeer tells a local service which user and process is at the other end of its Unix socket.
package ospeer

import (
	"errors"
	"net"
	"os"
	"os/user"
	"strconv"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/tailscale/peercred"
)

var ErrUnverified = errors.New("Unix peer credentials are incomplete or unsupported")

type Identity struct {
	UID int
	GID int
	PID int
}

func Get(connection net.Conn) (Identity, error) {
	credentials, err := peercred.Get(connection)
	if errors.Is(err, syscall.ENOTCONN) {
		// The peer hung up before its credentials were read. Callers still deny it, but it is an
		// ordinary disconnect, not an unverifiable peer (macOS gives ENOTCONN here; Linux keeps the
		// credentials after close).
		return Identity{}, err
	}
	if err != nil {
		return Identity{}, errors.Join(ErrUnverified, err)
	}
	uidText, uidOK := credentials.UserID()
	pid, pidOK := credentials.PID()
	uid, uidErr := strconv.Atoi(uidText)
	if !uidOK || !pidOK || uidErr != nil || uid < 0 || pid <= 0 {
		return Identity{}, ErrUnverified
	}
	account, err := user.LookupId(uidText)
	if err != nil && uid == os.Geteuid() {
		account, err = usermode.CurrentAccount() // this process's own uid, which a container need not list
	}
	if err != nil {
		return Identity{}, errors.Join(ErrUnverified, err)
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid < 0 {
		return Identity{}, ErrUnverified
	}
	return Identity{UID: uid, GID: gid, PID: pid}, nil
}
