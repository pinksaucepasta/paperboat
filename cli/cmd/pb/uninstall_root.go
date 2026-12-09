package main

// rootUninstall is the removal the root CLI runs after paperboatd's OpUninstall stopped both children, or when the
// service is already down (Fable D15): hostinstall.Uninstall(ctx) from P5 (Unix) and P6 (Windows). On this branch
// hostinstall still has the old Uninstall(ctx, Request), so the stub in stub_l9_p4*.go keeps the old purge.
// TODO(l9-p4): at integration set this to `func(c *cobra.Command) ([]string, error) { return nil,
// hostinstall.Uninstall(c.Context()) }` and delete stub_l9_p4*.go.
var rootUninstall = stubRootUninstall
