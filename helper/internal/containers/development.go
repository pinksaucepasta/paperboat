package containers

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// What make dev (helper/cmd/paperboat-dev-services) needs beside what the service of pbh does.

// ErrHostNetwork: the containers run, and this computer does not reach them.
var ErrHostNetwork = errors.New("the file storage runs, but nothing answers at " + storageS3 + ": this Docker does not share this computer's network")

// StorageAnswers waits until programs of this computer reach the file storage.
func StorageAnswers(ctx context.Context) error {
	for deadline := time.Now().Add(StartupTimeout); ; {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", storageS3)
		if err == nil {
			return conn.Close()
		}
		if time.Now().After(deadline) {
			return ErrHostNetwork
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// KeepServices has the file storage and the error tracker in dir run until ctx ends, as the service of pbh does. The containers stay.
func KeepServices(ctx context.Context, dir, email string, out io.Writer) {
	s := &serverRuntime{dir: dir, c: ServerConfig{Email: email}, owner: installationOwner(dir), out: out}
	var both sync.WaitGroup
	both.Go(func() { s.keepStorage(ctx) })
	both.Go(func() { s.keepTracker(ctx) })
	both.Wait()
}

// RemoveServices stops the containers of the file storage and the error tracker in dir and takes them away; the data stays.
func RemoveServices(ctx context.Context, dir string) error {
	const seconds = 10 // nobody waits for an answer of them any more
	names := []string{StorageContainer(dir), TrackerContainer(dir)}
	failed := make([]error, len(names))
	var all sync.WaitGroup
	for i, name := range names {
		all.Go(func() {
			defer safego.Report()
			failed[i] = stopOwned(ctx, name, installationOwner(dir), seconds)
		})
	}
	all.Wait()
	return errors.Join(failed...)
}

const trackerPasswordScript = `import sys
from apps.users.models import User
user = User.objects.filter(is_superuser=True, is_active=True).order_by("pk").first()
if not user.has_usable_password():
    user.set_password(sys.stdin.read())
    user.save()
print("password is set")
`

// GiveTrackerPassword gives the error tracker's first account password when it has none: nobody follows a TrackerLink.
func GiveTrackerPassword(ctx context.Context, dir, password string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	said, err := trackerShell(ctx, TrackerContainer(dir), trackerPasswordScript, func(to io.Writer) error {
		_, err := io.WriteString(to, password)
		return err
	})
	if err != nil || !strings.Contains(said, "password is set") {
		return errors.New("giving the error tracker's account its password failed") // what it said may quote it
	}
	return nil
}
