package hostruntimecmd

// Tests never purge the runner's own foreground state through removeUserSupervisor's fallback; the test that covers
// it stubs this itself.
// realPurgeLeftoverForeground is the production fallback, captured before init stubs it.
var realPurgeLeftoverForeground = purgeLeftoverForeground

func init() { purgeLeftoverForeground = func() error { return nil } }
