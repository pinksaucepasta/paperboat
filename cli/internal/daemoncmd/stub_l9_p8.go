package daemoncmd

import "github.com/spf13/cobra"

// AddMachineGuardCommand registered `pb daemon machine-guard run|install|uninstall`. The guard now runs inside
// paperboatd (machineguard.RunInProcess), so there is no command.
// TODO(l9-p3): remove the AddMachineGuardCommand(root) call in main.go, then this stub (D17: P3 owns main.go).
func AddMachineGuardCommand(*cobra.Command) {}
