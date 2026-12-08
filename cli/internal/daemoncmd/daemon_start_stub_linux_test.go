package daemoncmd

import "context"

// Tests never start a real background daemon from pb daemon start; the test that covers it stubs this itself.
func init() { ensureContainerDaemon = func(context.Context, string) error { return nil } }
