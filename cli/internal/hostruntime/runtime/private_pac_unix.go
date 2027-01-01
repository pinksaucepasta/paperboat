//go:build linux || darwin

package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// machineGuardPAC registers hostd's PAC with the machine guard over one long-lived connection (the guard drops it when the
// connection closes).
func machineGuardPAC() guardPAC {
	var mu sync.Mutex
	var client *machineguard.Client
	set := func(ctx context.Context, body string) error {
		mu.Lock()
		defer mu.Unlock()
		if client == nil {
			c, err := machineguard.Connect(ctx, "")
			if err != nil {
				return fmt.Errorf("%w: %w", ErrMachineGuardUnavailable, err)
			}
			client = c
		}
		err := client.SetLeasePAC(ctx, body)
		if err != nil || body == "" {
			err = errors.Join(err, client.Close())
			client = nil // the next call reconnects, and registers again on the new connection
		}
		return err
	}
	leave := func() error {
		mu.Lock()
		defer mu.Unlock()
		if client == nil {
			return nil
		}
		err := client.Close()
		client = nil
		return err
	}
	return newGuardPAC(set, leave, 0)
}
