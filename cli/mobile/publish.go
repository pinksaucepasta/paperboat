//go:build linux

package mobile

import (
	"cmp"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// servicePublish publishes a port of a machine, or a device or network near it, with the request the console's New
// service sends (console/components/services/publish-dialog.tsx). The server checks every value and who may.
func (c *Core) servicePublish(a arguments) (any, error) {
	in := api.ServicePublish{
		MachineID: a.str("machineId"), Kind: a.str("kind"), Name: a.str("name"),
		Port: int(a.integer("port")), Target: a.str("target"), Ports: a.str("ports"),
	}
	if in.Kind == wire.KindPort {
		in.Scope = wire.ScopeMachine
	}
	in.Name = cmp.Or(in.Name, wire.DefaultName(in.Kind, in.Target, nil))
	if in.MachineID == "" || in.Name == "" {
		return nil, failure("invalid_request", "A service needs a name.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	made, err := client.PublishService(ctx, in)
	if err != nil {
		return nil, apiFailure("Paperboat could not publish it", err)
	}
	return map[string]any{"name": made.Name, "host": made.FQDN}, nil
}

// exitOffer offers a machine as an exit node, or stops offering it.
func (c *Core) exitOffer(a arguments) (any, error) {
	machineID := a.str("machineId")
	offered, known := a["offered"].(bool)
	if machineID == "" || !known {
		return nil, failure("invalid_request", "This machine cannot be offered. Update the app.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := client.SetExitOffer(ctx, machineID, offered); err != nil {
		return nil, apiFailure("Paperboat could not change the exit node", err)
	}
	return nil, nil
}
