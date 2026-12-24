package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

type updateDependencies struct {
	daemonSnapshot func(context.Context) (localapi.Snapshot, error)
	releaseVersion func(context.Context) (string, error) // the version the server names, checked in our signed list; "" when it names none
}

type updateDependenciesKey struct{}

func defaultUpdateDependencies() updateDependencies {
	return updateDependencies{
		daemonSnapshot: readLocalDaemonSnapshot,
		releaseVersion: fetchSignedReleaseVersion,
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
