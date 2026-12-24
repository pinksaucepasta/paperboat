package localdaemon

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func tunnelCompletionItems(ctx context.Context, client *api.Client, machines []api.UserMachine, maximum int) ([]localapi.CompletionItem, error) {
	items := make([]localapi.CompletionItem, 0)
	environments := make(map[string]string, len(machines))
	for _, machine := range machines {
		environments[machine.ID] = machine.EnvironmentID
	}
	seen := make(map[string]bool)
	cursor := ""
	for len(items) < maximum {
		if seen[cursor] {
			return nil, api.ErrUnsafeTunnelResponse
		}
		seen[cursor] = true
		// Live tunnels only, as the list answers without a state: walking ended history cost ~600 ms per page on every daemon each minute.
		page, err := client.ListTunnelsV1Filtered(ctx, cursor, min(200, maximum-len(items)), nil)
		if err != nil {
			return nil, err
		}
		for _, tunnel := range page.Items {
			items = append(items, localapi.CompletionItem{Kind: "tunnel", Value: tunnel.Name, Description: completionDescription(tunnel.StableEndpoint, tunnel.SummaryCode), EnvironmentID: environments[tunnel.CreatedByHostID]})
		}
		if page.NextCursor == "" {
			break
		}
		if len(page.Items) == 0 {
			return nil, api.ErrUnsafeTunnelResponse
		}
		cursor = page.NextCursor
	}
	return items, nil
}
