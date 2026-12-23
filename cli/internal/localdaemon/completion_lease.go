package localdaemon

import (
	"context"
	"net/url"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func leaseCompletionItems(ctx context.Context, client *api.Client, machines []api.UserMachine, maximum int) ([]localapi.CompletionItem, error) {
	items := make([]localapi.CompletionItem, 0)
	environments := make(map[string]string, len(machines))
	for _, machine := range machines {
		environments[machine.ID] = machine.EnvironmentID
	}
	seen := make(map[string]bool)
	cursor := ""
	for len(items) < maximum {
		if seen[cursor] {
			return nil, api.ErrTunnelLeaseInvalid
		}
		seen[cursor] = true
		// Completion offers only live temporary tunnels; walking ended history cost ~600 ms per page on every daemon each minute.
		page, err := client.ListTunnelLeasesFiltered(ctx, cursor, min(200, maximum-len(items)), url.Values{"state": {"active"}})
		if err != nil {
			return nil, err
		}
		for _, leased := range page.Items {
			items = append(items, localapi.CompletionItem{Kind: "tunnel", Value: leased.ID, Description: completionDescription(leased.Endpoint, leased.State), EnvironmentID: environments[leased.OwnerMachineID]})
		}
		if page.NextCursor == "" {
			break
		}
		if len(page.Items) == 0 {
			return nil, api.ErrTunnelLeaseInvalid
		}
		cursor = page.NextCursor
	}
	return items, nil
}
