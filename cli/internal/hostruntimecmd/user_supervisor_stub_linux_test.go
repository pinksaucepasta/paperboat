package hostruntimecmd

// Tests never purge the runner's own foreground state through removeUserSupervisor's fallback; the test that covers
// it stubs this itself.

func init() { purgeLeftoverForeground = func() error { return nil } }
