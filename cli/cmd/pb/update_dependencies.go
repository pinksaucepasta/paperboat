package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

type updateDependencies struct {
	socket         func() (string, error)
	daemonSnapshot func(context.Context) (localapi.Snapshot, error)
	releaseVersion func(context.Context) (string, error) // the signed official release version, read without the updater
	activating     func() (bool, error)                  // Windows: the update activator service runs (the updater's pipe is closed meanwhile)
}

type updateDependenciesKey struct{}

func defaultUpdateDependencies() updateDependencies {
	return updateDependencies{
		socket:         updatedControlSocket,
		daemonSnapshot: readLocalDaemonSnapshot,
		releaseVersion: fetchSignedReleaseVersion,
		activating:     platformUpdateActivating,
	}
}

func updateDependenciesOf(ctx context.Context) updateDependencies {
	if ctx != nil {
		if deps, ok := ctx.Value(updateDependenciesKey{}).(updateDependencies); ok {
			return deps
		}
	}
	return defaultUpdateDependencies()
}
