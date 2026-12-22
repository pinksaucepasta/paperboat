//go:build linux

package mobile

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// deviceNameRead is the name this phone has on the server (what every machine list shows), which the person
// may have changed there; Settings shows it. The model name the app started with is only the first suggestion.
func (c *Core) deviceNameRead(arguments) (any, error) {
	client, id, err := c.ownApp()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	phone, err := client.GetUserMachine(ctx, id)
	if err != nil {
		return nil, apiFailure("Paperboat could not read this phone's name", err)
	}
	return map[string]any{"name": phone.Alias}, nil
}

// deviceRename names this phone on the server; the console shows the same name and can change it too.
func (c *Core) deviceRename(a arguments) (any, error) {
	if a.str("deviceName") == "" {
		return nil, failure("invalid_request", "Enter a name for this phone.", nil)
	}
	name, err := c.deviceNameFrom(a)
	if err != nil {
		return nil, err
	}
	client, id, err := c.ownApp()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	phone, err := client.RenamePhone(ctx, id, name)
	if err != nil {
		return nil, apiFailure("Paperboat could not rename this phone", err)
	}
	return map[string]any{"name": phone.Alias}, nil
}

// ownApp is the signed-in account's client and this phone's machine id.
func (c *Core) ownApp() (*api.Client, string, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, "", err
	}
	client, err := c.unscopedClient(s)
	if err != nil {
		return nil, "", err
	}
	return client, s.profile.MachineID, nil
}
