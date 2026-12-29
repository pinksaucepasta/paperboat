//go:build linux

package mobile

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// configClient reaches the person's own machines, whichever workspace is selected.
func (c *Core) configClient() (*api.Client, context.Context, context.CancelFunc, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, nil, nil, err
	}
	client, err := c.unscopedClient(s)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := client.SetWorkspace("personal"); err != nil {
		return nil, nil, nil, failure("internal", "Paperboat could not reach config sync.", err)
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	return client, ctx, cancel, nil
}

// configSyncTeamRequests lists what teams ask to sync to the signed-in person's own machines.
func (c *Core) configSyncTeamRequests(arguments) (any, error) {
	client, ctx, cancel, err := c.configClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	requests, err := client.ConfigTeamRequests(ctx)
	if err != nil {
		return nil, remoteFailure("Paperboat could not list config sync requests", err)
	}
	items := make([]map[string]any, 0, len(requests))
	for _, r := range requests {
		items = append(items, map[string]any{
			"machineId":      r.MachineID,
			"machineName":    r.MachineName,
			"teamId":         r.TeamID,
			"teamName":       r.TeamName,
			"repositoryId":   r.RepositoryID,
			"repositoryName": r.RepositoryName,
			"branch":         r.Branch,
			"changed":        r.Changed,
		})
	}
	return map[string]any{"items": items}, nil
}

// configSyncAnswerTeamRequest accepts or declines a team's request on the person's own machine.
func (c *Core) configSyncAnswerTeamRequest(a arguments) (any, error) {
	machineID, repositoryID := a.str("machineId"), a.str("repositoryId")
	accept, ok := a["accept"].(bool)
	if machineID == "" || repositoryID == "" || !ok {
		return nil, failure("invalid_request", "This answer cannot be sent. Update the app.", nil)
	}
	client, ctx, cancel, err := c.configClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := client.AnswerConfigTeamRequest(ctx, machineID, repositoryID, accept); err != nil {
		return nil, remoteFailure("Paperboat could not save your answer", err)
	}
	return nil, nil
}

// configSyncStatus reports whether one of the person's own machines syncs, and the version a stop names.
func (c *Core) configSyncStatus(a arguments) (any, error) {
	client, ctx, cancel, err := c.configClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	assignment, err := client.ConfigAssignment(ctx, a.str("machineId"))
	if err != nil {
		return nil, remoteFailure("Paperboat could not check config sync", err)
	}
	return map[string]any{"syncing": assignment.ConsentState == "accepted", "version": assignment.Version}, nil
}

func (c *Core) configSyncStop(a arguments) (any, error) {
	machineID, version := a.str("machineId"), a.integer("expectedVersion")
	if machineID == "" || version <= 0 {
		return nil, failure("invalid_request", "This request cannot be sent. Update the app.", nil)
	}
	client, ctx, cancel, err := c.configClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := client.RemoveConfigConsent(ctx, machineID, version); err != nil {
		return nil, remoteFailure("Paperboat could not stop syncing", err)
	}
	return nil, nil
}
