package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// readFileLists has this person's machines open the sealed file lists of requests, through this computer's daemon.
// Without an answer (no daemon, a machine away) a request shows its number of files and their size.
func readFileLists(ctx context.Context, client *api.Client, requests []string) map[string][]storedfiles.File {
	local := localPeerTunnel(ctx)
	if len(requests) == 0 || local.Client == nil {
		return nil
	}
	grants, err := client.FileListGrants(ctx, requests)
	if err != nil {
		return nil
	}
	return tunnel.ReadFileLists(ctx, local, grants)
}

// nameRequests adds the file names of live requests. A stored one names its files in the Inbox after delivery.
func nameRequests(ctx context.Context, client *api.Client, requests []api.TeamInboxRequest) {
	var sealed []string
	for _, request := range requests {
		if len(request.SealedManifest) > 0 && !request.Stored {
			sealed = append(sealed, request.RequestID)
		}
	}
	lists := hostDependenciesOf(ctx).fileLists(ctx, client, sealed)
	for i := range requests {
		requests[i].Name(lists[requests[i].RequestID])
	}
}
