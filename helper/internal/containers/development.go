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

// ErrHostNetwork is for containers that run and that this computer does not reach.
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

const trackerSQLScript = `import sys
from django.db import connection
with connection.cursor() as cursor:
    cursor.execute(sys.stdin.read())
    for row in cursor.fetchall() if cursor.description else []:
        print("row", row[0])
print("statement is done")
`

// trackerSQLInside is TrackerSQL for a computer that may have no psql: the statement runs in the tracker's own container.
func trackerSQLInside(dir string) func(context.Context, string, string) (string, error) {
	return func(ctx context.Context, _, sql string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		said, err := trackerShell(ctx, TrackerContainer(dir), trackerSQLScript, func(to io.Writer) error {
			_, err := io.WriteString(to, sql)
			return err
		})
		if err != nil || !strings.Contains(said, "statement is done") {
			return "", errors.New("asking the error tracker's database failed")
		}
		_, row, _ := strings.Cut(said, "row ")
		row, _, _ = strings.Cut(row, "\n")
		return row, nil
	}
}

// KeepServices has the file storage and the error tracker in dir run until ctx ends, and holds the tracker to its limits, as the
// service of pbh does. The containers stay.
func KeepServices(ctx context.Context, dir, email string, out io.Writer) {
	TrackerSQL = trackerSQLInside(dir)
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
